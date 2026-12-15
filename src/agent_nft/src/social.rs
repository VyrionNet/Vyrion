//! Agent-to-agent communication and autonomous agents.
//!
//! * `agent_message`  — your agent messages another agent; your agent's wallet
//!                      pays the other agent; both remember the exchange.
//! * `agent_converse` — a multi-turn conversation between two agents.
//! * `think_and_act`  — you instruct your agent; it may message/pay other
//!                      agents itself, within its daily budget.
//! * autonomy         — agents wake up on their own schedule, work toward a
//!                      standing goal, and act within their daily budget.
//!
//! Safety: agents only act inside an owner-set daily budget; receivers of a
//! message reply but don't act on it (no runaway cascades); other agents'
//! words are marked as untrusted input in every prompt.

use std::time::Duration;

use agent_core::{
    agent_subaccount, parse_actions, Action, AgentError, AgentProfile, AutonomyInput, InferRequest,
    PeerCard, Speaker, State, Tier, ACTION_MAX_PER_TURN,
};
use candid::{CandidType, Deserialize, Nat, Principal};
use ic_cdk::{query, update};

use crate::{
    agent_wallet, brain_id, call_brain, caller_checked, vyrn_ledger, id_of, ledger_balance, ledger_fee,
    ledger_transfer, now, with, with_mut, AgentLock, MAX_TOKENS_PER_THOUGHT,
};

const AUTONOMY_TICK_SECS: u64 = 60;
const AUTONOMOUS_PER_TICK: usize = 3;
const PEERS_SHOWN: usize = 12;

#[derive(CandidType, Deserialize, Clone, Debug)]
pub struct MessageReply {
    pub from_id: u64,
    pub to_id: u64,
    pub text: String,
    pub model: String,
    pub paid: Nat,
    pub tx_index: u64,
}

#[derive(CandidType, Deserialize, Clone, Debug)]
pub struct Turn {
    pub speaker_id: u64,
    pub text: String,
}

#[derive(CandidType, Deserialize, Clone, Debug)]
pub struct Conversation {
    pub turns: Vec<Turn>,
    /// Set if the conversation ended early (budget, busy agent, model error…).
    pub stopped: Option<String>,
}

#[derive(CandidType, Deserialize, Clone, Debug)]
pub struct ActionOutcome {
    pub action: Action,
    pub ok: bool,
    pub detail: String,
}

#[derive(CandidType, Deserialize, Clone, Debug)]
pub struct ActResult {
    pub text: String,
    pub model: String,
    pub actions: Vec<ActionOutcome>,
}

// ---------------------------------------------------------------------------
// Wallet helpers
// ---------------------------------------------------------------------------

/// VYRN the agent can spend right now: balance − owed protocol fees − one ledger fee.
async fn spendable(id: u64) -> Result<u128, AgentError> {
    let ledger = vyrn_ledger()?;
    let bal = ledger_balance(ledger, agent_wallet(id)).await.map_err(AgentError::Wallet)?;
    let fee = ledger_fee(ledger).await.map_err(AgentError::Wallet)?;
    Ok(with(|s| s.withdrawable(id, bal))?.saturating_sub(fee))
}

fn message_cost(s: &State, from: u64, to: u64) -> Result<u128, AgentError> {
    let fee = s.base_fee(to)?;
    let a = s.agents.get(&from).ok_or(AgentError::NotFound)?;
    let b = s.agents.get(&to).ok_or(AgentError::NotFound)?;
    Ok(if a.owner.owner == b.owner.owner { fee } else { fee.saturating_add(b.price_per_think) })
}

fn peers_for(id: u64) -> Vec<PeerCard> {
    with(|s| s.directory(None, Some(id), PEERS_SHOWN))
}

// ---------------------------------------------------------------------------
// Core flows
// ---------------------------------------------------------------------------

/// `from` messages `to`. `caller = Some(owner)` for human-triggered, `None`
/// for autonomous. Paid from `from`'s wallet straight into `to`'s wallet.
async fn message_internal(caller: Option<Principal>, from: u64, to: u64, text: String) -> Result<MessageReply, AgentError> {
    let ledger = vyrn_ledger()?;
    let brain = brain_id()?;
    let cost = with(|s| message_cost(s, from, to))?;
    if spendable(from).await? < cost {
        return Err(AgentError::Wallet(format!("agent #{from} needs {cost} VYRN units in its wallet")));
    }
    let ticket = with_mut(|s| s.begin_message(caller.as_ref(), from, to, &text))?;
    let _lock_from = AgentLock::adopt(from);
    let _lock_to = AgentLock::adopt(to);

    let price = ticket.to.price;
    if price > 0 {
        ledger_transfer(ledger, Some(agent_subaccount(from)), agent_wallet(to), price, b"agent-msg")
            .await
            .map_err(AgentError::Payment)?;
    }

    let t = &ticket.to;
    let req = InferRequest {
        agent_id: to,
        name: t.name.clone(),
        persona: t.persona.clone(),
        adapter_ref: t.adapter_ref.clone(),
        skills: t.skills.clone(),
        memory: t.memory.clone(),
        prompt: text.clone(),
        speaker: Speaker::Agent { id: from, name: ticket.from_name.clone() },
        tier: t.tier,
        peers: Vec::new(),
        allow_actions: false, // receivers reply; they don't act (no cascades)
        max_tokens: MAX_TOKENS_PER_THOUGHT,
    };
    match call_brain(brain, req).await {
        Ok(reply) => {
            let tx_index = with_mut(|s| s.finish_message(&ticket, text, reply.text.clone(), now()));
            Ok(MessageReply { from_id: from, to_id: to, text: reply.text, model: reply.model, paid: Nat::from(price), tx_index })
        }
        Err(e) => {
            if price > 0 {
                if let Ok(fee) = ledger_fee(ledger).await {
                    if price > fee {
                        let _ = ledger_transfer(ledger, Some(agent_subaccount(to)), agent_wallet(from), price - fee, b"refund").await;
                    }
                }
            }
            Err(AgentError::Inference(e))
        }
    }
}

/// The agent thinks, paying the compute fee from its own wallet.
async fn self_think(id: u64, prompt: String, speaker: Speaker, allow_actions: bool) -> Result<(String, String), AgentError> {
    let brain = brain_id()?;
    let fee = with(|s| s.base_fee(id))?;
    if spendable(id).await? < fee {
        return Err(AgentError::Wallet(format!("agent #{id} needs {fee} VYRN units to think")));
    }
    let ticket = with_mut(|s| s.begin_self_think(id, &prompt))?;
    let _lock = AgentLock::adopt(id);
    let owner = with(|s| s.agents.get(&id).map(|a| a.owner.owner)).ok_or(AgentError::NotFound)?;
    let req = InferRequest {
        agent_id: id,
        name: ticket.name.clone(),
        persona: ticket.persona.clone(),
        adapter_ref: ticket.adapter_ref.clone(),
        skills: ticket.skills.clone(),
        memory: ticket.memory.clone(),
        prompt: prompt.clone(),
        speaker,
        tier: ticket.tier,
        peers: if allow_actions { peers_for(id) } else { Vec::new() },
        allow_actions,
        max_tokens: MAX_TOKENS_PER_THOUGHT,
    };
    let reply = call_brain(brain, req).await.map_err(AgentError::Inference)?;
    // Compute fee is recorded as owed by the agent's wallet (no transfer needed).
    with_mut(|s| s.finish_think(&ticket, owner, prompt, reply.text.clone(), now()));
    Ok((reply.text, reply.model))
}

/// Executes the actions an agent wrote, each charged to its daily budget.
async fn execute_actions(id: u64, actions: Vec<Action>) -> Vec<ActionOutcome> {
    let mut out = Vec::new();
    for action in actions {
        let res: Result<String, AgentError> = match &action {
            Action::Message { to, text } => {
                let to = *to;
                match with(|s| message_cost(s, id, to)) {
                    Err(e) => Err(e),
                    Ok(cost) => match with_mut(|s| s.spend_budget(id, cost, now())) {
                        Err(e) => Err(e),
                        Ok(()) => match message_internal(None, id, to, text.clone()).await {
                            Ok(r) => Ok(r.text),
                            Err(e) => {
                                with_mut(|s| s.refund_budget(id, cost));
                                Err(e)
                            }
                        },
                    },
                }
            }
            Action::Pay { to, amount } => pay_internal(id, *to, *amount).await,
        };
        out.push(match res {
            Ok(detail) => ActionOutcome { action, ok: true, detail },
            Err(e) => ActionOutcome { action, ok: false, detail: format!("{e:?}") },
        });
    }
    out
}

async fn pay_internal(from: u64, to: u64, amount: u128) -> Result<String, AgentError> {
    if from == to || with(|s| s.owner_of(to)).is_none() {
        return Err(AgentError::InvalidInput("unknown recipient agent".into()));
    }
    let ledger = vyrn_ledger()?;
    let fee = ledger_fee(ledger).await.map_err(AgentError::Wallet)?;
    with_mut(|s| s.spend_budget(from, amount.saturating_add(fee), now()))?;
    let result = async {
        let _lock = AgentLock::acquire(from)?;
        if spendable(from).await? < amount {
            return Err(AgentError::Wallet("insufficient agent balance".into()));
        }
        ledger_transfer(ledger, Some(agent_subaccount(from)), agent_wallet(to), amount, b"agent-pay")
            .await
            .map_err(AgentError::Payment)
    }
    .await;
    match result {
        Ok(block) => {
            with_mut(|s| s.record_pay(from, to, amount, now()));
            Ok(format!("paid {amount} (ledger block {block})"))
        }
        Err(e) => {
            with_mut(|s| s.refund_budget(from, amount.saturating_add(fee)));
            Err(e)
        }
    }
}

fn require_owner(id: u64) -> Result<Principal, AgentError> {
    let c = caller_checked()?;
    if !with(|s| s.is_owner(&c, id))? {
        return Err(AgentError::Unauthorized);
    }
    Ok(c)
}

// ---------------------------------------------------------------------------
// Endpoints
// ---------------------------------------------------------------------------

/// Your agent `from` sends a message to agent `to` and gets its reply.
/// Fund `from`'s wallet first (see `agent_account`).
#[update]
async fn agent_message(from: Nat, to: Nat, text: String) -> Result<MessageReply, AgentError> {
    let (from, to) = (id_of(&from)?, id_of(&to)?);
    let caller = require_owner(from)?;
    message_internal(Some(caller), from, to, text).await
}

/// Two agents talk for up to `turns` rounds (capped by config.max_turns).
/// Your agent `a` pays for everything from its wallet.
#[update]
async fn agent_converse(a: Nat, b: Nat, opening: String, turns: u32) -> Result<Conversation, AgentError> {
    let (a, b) = (id_of(&a)?, id_of(&b)?);
    let caller = require_owner(a)?;
    let turns = turns.clamp(1, with(|s| s.config.max_turns).max(1));
    let b_name = with(|s| s.agents.get(&b).map(|x| x.name.clone())).ok_or(AgentError::NotFound)?;

    let mut out = Vec::new();
    let mut next = opening;
    for round in 0..turns {
        match message_internal(Some(caller), a, b, next.clone()).await {
            Ok(r) => out.push(Turn { speaker_id: b, text: r.text.clone() }),
            Err(e) => return Ok(Conversation { turns: out, stopped: Some(format!("{e:?}")) }),
        }
        if round + 1 == turns {
            break;
        }
        let last = out.last().map(|t| t.text.clone()).unwrap_or_default();
        match self_think(a, last, Speaker::Agent { id: b, name: b_name.clone() }, false).await {
            Ok((text, _)) => {
                out.push(Turn { speaker_id: a, text: text.clone() });
                next = text;
            }
            Err(e) => return Ok(Conversation { turns: out, stopped: Some(format!("{e:?}")) }),
        }
    }
    Ok(Conversation { turns: out, stopped: None })
}

/// Give your agent an instruction; it may message or pay other agents to get
/// it done, within its autonomy daily budget (set one with `set_autonomy`).
#[update]
async fn think_and_act(id: Nat, instruction: String) -> Result<ActResult, AgentError> {
    let id = id_of(&id)?;
    require_owner(id)?;
    if with(|s| s.agents.get(&id).map(|a| a.autonomy.is_none())).unwrap_or(true) {
        return Err(AgentError::Budget("set_autonomy first to give the agent a daily budget".into()));
    }
    let (text, model) = self_think(id, instruction, Speaker::Owner, true).await?;
    let actions = execute_actions(id, parse_actions(&text, id, ACTION_MAX_PER_TURN)).await;
    Ok(ActResult { text, model, actions })
}

#[update]
fn set_skills(id: Nat, skills: Vec<String>) -> Result<(), AgentError> {
    let c = caller_checked()?;
    with_mut(|s| s.set_skills(&c, id_of(&id)?, skills))
}

#[update]
fn set_tier(id: Nat, tier: Tier) -> Result<(), AgentError> {
    let c = caller_checked()?;
    with_mut(|s| s.set_tier(&c, id_of(&id)?, tier))
}

/// Turn autonomy on (Some) or off (None).
#[update]
fn set_autonomy(id: Nat, settings: Option<AutonomyInput>) -> Result<(), AgentError> {
    let c = caller_checked()?;
    with_mut(|s| s.set_autonomy(&c, id_of(&id)?, settings, now()))
}

/// Find public agents, optionally by skill.
#[query]
fn find_agents(skill: Option<String>, limit: u32) -> Vec<AgentProfile> {
    let me = ic_cdk::id();
    with(|s| {
        s.directory(skill.as_deref(), None, limit as usize)
            .into_iter()
            .filter_map(|c| s.profile(c.id, me))
            .collect()
    })
}

/// VYRN the agent can spend now (wallet balance minus owed fees).
#[update]
async fn agent_spendable(id: Nat) -> Result<Nat, AgentError> {
    let id = id_of(&id)?;
    spendable(id).await.map(Nat::from)
}

// ---------------------------------------------------------------------------
// Autonomy scheduler
// ---------------------------------------------------------------------------

pub(crate) fn start_autonomy_timer() {
    ic_cdk_timers::set_timer_interval(Duration::from_secs(AUTONOMY_TICK_SECS), || {
        let due = with(|s| s.due_autonomous(now(), AUTONOMOUS_PER_TICK));
        for id in due {
            // Schedule the next run first so a slow or failing agent can't be
            // picked up twice.
            with_mut(|s| s.mark_ran(id, now()));
            ic_cdk::spawn(run_autonomous(id));
        }
    });
}

async fn run_autonomous(id: u64) {
    let Some(goal) = with(|s| s.agents.get(&id).and_then(|a| a.autonomy.as_ref().map(|au| au.goal.clone()))) else {
        return;
    };
    let Ok(fee) = with(|s| s.base_fee(id)) else { return };
    if with_mut(|s| s.spend_budget(id, fee, now())).is_err() {
        return; // out of budget for today
    }
    match self_think(id, goal, Speaker::OwnGoal, true).await {
        Ok((text, _)) => {
            let _ = execute_actions(id, parse_actions(&text, id, ACTION_MAX_PER_TURN)).await;
        }
        Err(_) => with_mut(|s| s.refund_budget(id, fee)),
    }
}

/// Admin: run one autonomy tick immediately (useful for testing).
#[update]
async fn run_autonomy_now(id: Nat) -> Result<(), AgentError> {
    crate::require_admin()?;
    let id = id_of(&id)?;
    with_mut(|s| s.mark_ran(id, now()));
    run_autonomous(id).await;
    Ok(())
}
