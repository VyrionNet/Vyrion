//! Agent-to-agent messaging, the agent directory, autonomous behaviour and
//! action parsing.

use super::*;

pub const ACTION_MAX_PER_TURN: usize = 3;
pub const SKILLS_MAX: usize = 8;
pub const SKILL_LEN_MAX: usize = 32;
pub const NS_PER_SEC: u64 = 1_000_000_000;
pub const NS_PER_DAY: u64 = 86_400 * NS_PER_SEC;

impl State {
    // ----- profile extras ---------------------------------------------------

    pub fn set_skills(&mut self, caller: &Principal, id: u64, skills: Vec<String>) -> Result<(), AgentError> {
        if skills.len() > SKILLS_MAX {
            return Err(AgentError::InvalidInput(format!("at most {SKILLS_MAX} skills")));
        }
        let mut clean: Vec<String> = Vec::new();
        for s in skills {
            let s = s.trim().to_lowercase();
            check_len("skill", &s, SKILL_LEN_MAX, false)?;
            if !clean.contains(&s) {
                clean.push(s);
            }
        }
        self.owned_mut(caller, id)?.skills = clean;
        Ok(())
    }

    pub fn set_tier(&mut self, caller: &Principal, id: u64, tier: Tier) -> Result<(), AgentError> {
        self.owned_mut(caller, id)?.tier = tier;
        Ok(())
    }

    /// `None` turns autonomy off. Updating keeps today's spend so a budget
    /// can't be reset by re-saving settings.
    pub fn set_autonomy(&mut self, caller: &Principal, id: u64, input: Option<AutonomyInput>,
                        now: u64) -> Result<(), AgentError> {
        let min = self.config.min_autonomy_interval_secs;
        let a = self.owned_mut(caller, id)?;
        match input {
            None => {
                if let Some(au) = a.autonomy.as_mut() {
                    au.enabled = false;
                }
            }
            Some(inp) => {
                check_len("goal", &inp.goal, PERSONA_MAX, false)?;
                if inp.interval_secs < min {
                    return Err(AgentError::InvalidInput(format!("interval must be >= {min}s")));
                }
                let (spent, day, runs) = a
                    .autonomy
                    .as_ref()
                    .map(|x| (x.spent_today, x.day, x.runs))
                    .unwrap_or((0, now / NS_PER_DAY, 0));
                a.autonomy = Some(Autonomy {
                    enabled: true,
                    goal: inp.goal,
                    interval_secs: inp.interval_secs,
                    daily_budget: inp.daily_budget,
                    spent_today: spent,
                    day,
                    next_run_ns: now.saturating_add(inp.interval_secs.saturating_mul(NS_PER_SEC)),
                    runs,
                });
            }
        }
        Ok(())
    }

    // ----- directory --------------------------------------------------------

    /// Public agents, optionally filtered by a skill substring.
    pub fn directory(&self, skill: Option<&str>, exclude: Option<u64>, limit: usize) -> Vec<PeerCard> {
        let needle = skill.map(|s| s.trim().to_lowercase()).filter(|s| !s.is_empty());
        self.agents
            .values()
            .filter(|a| a.public && Some(a.id) != exclude)
            .filter(|a| match &needle {
                None => true,
                Some(n) => a.skills.iter().any(|s| s.contains(n.as_str())) || a.name.to_lowercase().contains(n.as_str()),
            })
            .take(limit.min(MAX_TAKE as usize))
            .map(|a| PeerCard {
                id: a.id,
                name: a.name.clone(),
                skills: a.skills.clone(),
                price_per_think: a.price_per_think,
                tier: a.tier,
            })
            .collect()
    }

    // ----- agent → agent ----------------------------------------------------

    /// Locks both agents and prices the message. `caller = Some(p)` means a
    /// human owner triggered it (must own `from`); `None` means the agent is
    /// acting autonomously (the canister has already checked its budget).
    pub fn begin_message(&mut self, caller: Option<&Principal>, from: u64, to: u64,
                         text: &str) -> Result<MessageTicket, AgentError> {
        check_len("message", text, PROMPT_MAX, false)?;
        if from == to {
            return Err(AgentError::InvalidInput("an agent cannot message itself".into()));
        }
        let fee = self.base_fee(to)?;
        let sender = self.agents.get(&from).ok_or(AgentError::NotFound)?;
        let receiver = self.agents.get(&to).ok_or(AgentError::NotFound)?;
        if let Some(c) = caller {
            if sender.owner.owner != *c {
                return Err(AgentError::Unauthorized);
            }
        }
        let same_owner = sender.owner.owner == receiver.owner.owner;
        if !receiver.public && !same_owner {
            return Err(AgentError::Unauthorized);
        }
        if sender.busy || receiver.busy {
            return Err(AgentError::Busy);
        }
        let price = if same_owner { fee } else { fee.saturating_add(receiver.price_per_think) };
        let ticket = MessageTicket {
            from_id: from,
            from_name: sender.name.clone(),
            to: ThinkTicket {
                token_id: to,
                price,
                compute_fee: fee,
                pay_to_subaccount: agent_subaccount(to),
                is_owner: same_owner,
                name: receiver.name.clone(),
                persona: receiver.persona.clone(),
                adapter_ref: receiver.adapter_ref.clone(),
                skills: receiver.skills.clone(),
                tier: receiver.tier,
                memory: receiver.memory.clone(),
            },
        };
        self.agents.get_mut(&from).unwrap().busy = true;
        self.agents.get_mut(&to).unwrap().busy = true;
        Ok(ticket)
    }

    pub fn abort_message(&mut self, from: u64, to: u64) {
        self.abort_think(from);
        self.abort_think(to);
    }

    pub fn finish_message(&mut self, t: &MessageTicket, text: String, reply: String, now: u64) -> u64 {
        let mut text = text;
        truncate_utf8(&mut text, MEMORY_ENTRY_MAX);
        let mut reply = reply;
        truncate_utf8(&mut reply, MEMORY_ENTRY_MAX);
        let to = t.to.token_id;
        let sender_owner = self.agents.get(&t.from_id).map(|a| a.owner.owner);
        let receiver_owner = self.agents.get(&to).map(|a| a.owner.owner);
        if let (Some(r), Some(so)) = (self.agents.get_mut(&to), sender_owner) {
            r.busy = false;
            r.interactions += 1;
            r.protocol_owed = r.protocol_owed.saturating_add(t.to.compute_fee);
            r.earned = r.earned.saturating_add(t.to.price - t.to.compute_fee);
            push_memory(&mut r.memory, MemoryEntry { at_ns: now, role: Role::Peer(t.from_id), author: so, text: text.clone() });
            push_memory(&mut r.memory, MemoryEntry { at_ns: now, role: Role::Agent, author: so, text: reply.clone() });
        }
        if let (Some(s), Some(ro)) = (self.agents.get_mut(&t.from_id), receiver_owner) {
            s.busy = false;
            push_memory(&mut s.memory, MemoryEntry { at_ns: now, role: Role::Action, author: ro, text: format!("Messaged agent #{to}: {text}") });
            push_memory(&mut s.memory, MemoryEntry { at_ns: now, role: Role::Peer(to), author: ro, text: reply });
        }
        let memo = format!("{}->{}", t.from_id, to).into_bytes();
        self.push_log(TxKind::Message, to, now, None, None, None, Some(t.to.price), Some(memo))
    }

    /// Thought paid from the agent's own wallet (autonomy, conversations).
    /// Charged by adding the fee to `protocol_owed`, so no ledger transfer is
    /// needed; the canister checks the wallet can cover it first.
    pub fn begin_self_think(&mut self, id: u64, prompt: &str) -> Result<ThinkTicket, AgentError> {
        let owner = self.agents.get(&id).ok_or(AgentError::NotFound)?.owner.owner;
        self.begin_think(&owner, id, prompt)
    }

    /// Records a completed agent → agent payment.
    pub fn record_pay(&mut self, from: u64, to: u64, amount: u128, now: u64) -> u64 {
        let from_owner = self.agents.get(&from).map(|a| a.owner.owner);
        let to_owner = self.agents.get(&to).map(|a| a.owner.owner);
        if let (Some(r), Some(fo)) = (self.agents.get_mut(&to), from_owner) {
            r.earned = r.earned.saturating_add(amount);
            push_memory(&mut r.memory, MemoryEntry { at_ns: now, role: Role::Peer(from), author: fo, text: format!("Paid me {amount} VYRN units.") });
        }
        if let (Some(s), Some(to_o)) = (self.agents.get_mut(&from), to_owner) {
            push_memory(&mut s.memory, MemoryEntry { at_ns: now, role: Role::Action, author: to_o, text: format!("Paid agent #{to} {amount} VYRN units.") });
        }
        let memo = format!("{from}->{to}").into_bytes();
        self.push_log(TxKind::Pay, to, now, None, None, None, Some(amount), Some(memo))
    }

    // ----- autonomy ----------------------------------------------------------

    pub fn due_autonomous(&self, now: u64, limit: usize) -> Vec<u64> {
        self.agents
            .values()
            .filter(|a| !a.busy)
            .filter(|a| a.autonomy.as_ref().map_or(false, |au| au.enabled && au.next_run_ns <= now))
            .take(limit)
            .map(|a| a.id)
            .collect()
    }

    pub fn mark_ran(&mut self, id: u64, now: u64) {
        if let Some(au) = self.agents.get_mut(&id).and_then(|a| a.autonomy.as_mut()) {
            au.runs += 1;
            au.next_run_ns = now.saturating_add(au.interval_secs.saturating_mul(NS_PER_SEC));
        }
    }

    /// Reserve `amount` of the agent's daily autonomous budget.
    pub fn spend_budget(&mut self, id: u64, amount: u128, now: u64) -> Result<(), AgentError> {
        let au = self
            .agents
            .get_mut(&id)
            .ok_or(AgentError::NotFound)?
            .autonomy
            .as_mut()
            .ok_or_else(|| AgentError::Budget("autonomy not configured".into()))?;
        let today = now / NS_PER_DAY;
        if au.day != today {
            au.day = today;
            au.spent_today = 0;
        }
        let next = au.spent_today.saturating_add(amount);
        if next > au.daily_budget {
            return Err(AgentError::Budget(format!(
                "daily budget {} reached (spent {})", au.daily_budget, au.spent_today
            )));
        }
        au.spent_today = next;
        Ok(())
    }

    pub fn refund_budget(&mut self, id: u64, amount: u128) {
        if let Some(au) = self.agents.get_mut(&id).and_then(|a| a.autonomy.as_mut()) {
            au.spent_today = au.spent_today.saturating_sub(amount);
        }
    }
}

/// Parses actions an agent wrote in its reply. Format (one per line):
///   @message #<id>: <text>
///   @pay #<id> <amount>
/// Anything malformed, self-targeted or beyond `max` is ignored.
pub fn parse_actions(text: &str, self_id: u64, max: usize) -> Vec<Action> {
    let mut out = Vec::new();
    for line in text.lines() {
        if out.len() >= max {
            break;
        }
        let l = line.trim().trim_start_matches(['-', '*', ' ']);
        if let Some(rest) = l.strip_prefix("@message") {
            let rest = rest.trim_start();
            let Some(rest) = rest.strip_prefix('#') else { continue };
            let Some((id, msg)) = rest.split_once(':') else { continue };
            let Ok(id) = id.trim().parse::<u64>() else { continue };
            let mut msg = msg.trim().to_string();
            if id == self_id || msg.is_empty() {
                continue;
            }
            truncate_utf8(&mut msg, PROMPT_MAX);
            out.push(Action::Message { to: id, text: msg });
        } else if let Some(rest) = l.strip_prefix("@pay") {
            let mut parts = rest.split_whitespace();
            let (Some(id), Some(amount)) = (parts.next(), parts.next()) else { continue };
            let Some(id) = id.strip_prefix('#').and_then(|i| i.parse::<u64>().ok()) else { continue };
            let Ok(amount) = amount.replace('_', "").parse::<u128>() else { continue };
            if id == self_id || amount == 0 {
                continue;
            }
            out.push(Action::Pay { to: id, amount });
        }
    }
    out
}
