//! agent_core — the state machine behind every AI agent token.
//!
//! Each token (ICRC-7 NFT) *is* an agent: it owns a unique mind (name, persona,
//! fine-tune adapter reference, rolling memory), its own wallet (an ICRC-1
//! subaccount usable with ANY ICRC-1 ledger) and its own threshold-ECDSA key
//! (derived per token id by the canister layer).
//!
//! This crate has no Internet Computer dependencies so the rules can be unit
//! tested natively. The canister (`agent_nft`) enables the `candid` feature and
//! wraps these methods in ICRC-7 / ICRC-37 endpoints.

use std::collections::BTreeMap;

// ---------------------------------------------------------------------------
// Principal: real IC principal inside the canister, a byte wrapper in tests.
// ---------------------------------------------------------------------------
#[cfg(feature = "candid")]
pub use candid::Principal;

#[cfg(not(feature = "candid"))]
#[derive(Clone, Copy, Debug, PartialEq, Eq, PartialOrd, Ord, Hash)]
pub struct Principal(pub [u8; 8]);

#[cfg(not(feature = "candid"))]
impl Principal {
    pub fn anonymous() -> Self {
        Principal([0x04, 0, 0, 0, 0, 0, 0, 0])
    }
}

macro_rules! types {
    ($($item:item)*) => {
        $(
            #[cfg_attr(feature = "candid", derive(candid::CandidType, serde::Deserialize))]
            $item
        )*
    };
}

// ---------------------------------------------------------------------------
// Limits
// ---------------------------------------------------------------------------
pub const NAME_MAX: usize = 64;
pub const PERSONA_MAX: usize = 4_096;
pub const PROMPT_MAX: usize = 2_048;
pub const MEMORY_ENTRY_MAX: usize = 2_048;
pub const MEMORY_CAP: usize = 64; // rolling window kept per agent
pub const MAX_APPROVALS_PER_TOKEN: usize = 8;
pub const DEFAULT_TAKE: u64 = 100;
pub const MAX_TAKE: u64 = 500;

/// Tag for agent wallet subaccounts: 0x41 ('A') followed by zeros, token id in
/// the last 8 bytes (big-endian). Deterministic, collision-free, and readable
/// by any exchange or explorer without hashing.
pub const AGENT_SUBACCOUNT_TAG: u8 = 0x41;

types! {
    /// ICRC-1 account.
    #[derive(Clone, Copy, Debug, PartialEq, Eq, PartialOrd, Ord)]
    pub struct Account {
        pub owner: Principal,
        pub subaccount: Option<[u8; 32]>,
    }

    #[derive(Clone, Copy, Debug, PartialEq, Eq)]
    pub enum Role {
        /// A human talking to the agent.
        User,
        /// The agent's own reply.
        Agent,
        /// Owner-written note.
        Note,
        /// Another agent (by token id) talking to this one.
        Peer(u64),
        /// Something this agent did (messaged/paid another agent).
        Action,
    }

    /// Which brain an agent thinks with.
    #[derive(Clone, Copy, Debug, PartialEq, Eq)]
    pub enum Tier {
        /// Open model running on Internet Computer nodes (decentralized).
        OnChain,
        /// Larger open models pooled across the miner network's nodes (no
        /// central provider). Served once the mesh is live.
        Mesh,
    }

    /// Owner-configured autonomous behaviour.
    #[derive(Clone, Debug, PartialEq, Eq)]
    pub struct Autonomy {
        pub enabled: bool,
        pub goal: String,
        pub interval_secs: u64,
        /// Max VYRN the agent may spend per UTC day on its own (thinking,
        /// messaging other agents, paying other agents).
        pub daily_budget: u128,
        pub spent_today: u128,
        pub day: u64,
        pub next_run_ns: u64,
        pub runs: u64,
    }

    #[derive(Clone, Debug, PartialEq, Eq)]
    pub struct AutonomyInput {
        pub goal: String,
        pub interval_secs: u64,
        pub daily_budget: u128,
    }

    /// Directory entry other agents see when deciding whom to contact.
    #[derive(Clone, Debug, PartialEq, Eq)]
    pub struct PeerCard {
        pub id: u64,
        pub name: String,
        pub skills: Vec<String>,
        pub price_per_think: u128,
        pub tier: Tier,
    }

    /// Who is speaking to the agent in this inference.
    #[derive(Clone, Debug, PartialEq, Eq)]
    pub enum Speaker {
        Owner,
        Human,
        Agent { id: u64, name: String },
        /// Autonomous wake-up: the agent works on its own goal.
        OwnGoal,
    }

    /// An action an agent decided to take (parsed from its reply).
    #[derive(Clone, Debug, PartialEq, Eq)]
    pub enum Action {
        Message { to: u64, text: String },
        Pay { to: u64, amount: u128 },
    }

    #[derive(Clone, Copy, Debug, PartialEq, Eq)]
    pub enum ChatRole { System, User, Assistant }

    #[derive(Clone, Debug, PartialEq, Eq)]
    pub struct ChatLine {
        pub role: ChatRole,
        pub content: String,
    }

    #[derive(Clone, Debug, PartialEq, Eq)]
    pub struct MemoryEntry {
        pub at_ns: u64,
        pub role: Role,
        pub author: Principal,
        pub text: String,
    }

    #[derive(Clone, Debug, PartialEq, Eq)]
    pub struct Approval {
        pub spender: Account,
        pub expires_at_ns: Option<u64>,
    }

    #[derive(Clone, Debug, PartialEq, Eq)]
    pub struct Agent {
        pub id: u64,
        pub owner: Account,
        pub name: String,
        pub persona: String,
        /// Hash/ID of this agent's fine-tune layer stored in the brain canister.
        pub adapter_ref: Option<String>,
        pub memory: Vec<MemoryEntry>,
        pub created_at_ns: u64,
        pub interactions: u64,
        /// Lifetime VYRN earned from other users talking to this agent.
        pub earned: u128,
        /// Price other users pay per `think` (on top of the compute fee).
        pub price_per_think: u128,
        /// If false, only the owner can talk to the agent.
        pub public: bool,
        /// Compute fees collected into this agent's wallet but owed to the
        /// protocol treasury; withdrawals must leave this much behind.
        pub protocol_owed: u128,
        pub approvals: Vec<Approval>,
        /// True while a think call is awaiting payment / inference.
        pub busy: bool,
        /// Short skill tags used by the directory so agents can find each other.
        pub skills: Vec<String>,
        pub tier: Tier,
        pub autonomy: Option<Autonomy>,
    }

    /// Public view of an agent (memory is private to the owner).
    #[derive(Clone, Debug, PartialEq, Eq)]
    pub struct AgentProfile {
        pub id: u64,
        pub owner: Account,
        pub name: String,
        pub persona: String,
        pub adapter_ref: Option<String>,
        pub created_at_ns: u64,
        pub interactions: u64,
        pub earned: u128,
        pub price_per_think: u128,
        pub public: bool,
        pub memory_len: u64,
        pub wallet: Account,
        pub skills: Vec<String>,
        pub tier: Tier,
        pub autonomy: Option<Autonomy>,
    }

    #[derive(Clone, Debug, PartialEq, Eq)]
    pub struct Config {
        pub name: String,
        pub symbol: String,
        pub description: String,
        pub supply_cap: u64,
        /// Price in VYRN to self-mint an agent (paid to treasury).
        pub mint_price: u128,
        pub mint_enabled: bool,
        /// Fee for every think call, kept for the protocol to pay compute.
        pub compute_fee: u128,
        /// Extra fee per thought for agents on the Mesh tier.
        pub mesh_fee: u128,
        /// Max turns in one agent-to-agent conversation.
        pub max_turns: u32,
        /// Shortest allowed autonomous wake-up interval.
        pub min_autonomy_interval_secs: u64,
        pub default_price_per_think: u128,
        pub vyrn_ledger: Option<Principal>,
        pub brain: Option<Principal>,
        pub treasury: Account,
        /// "dfx_test_key" locally, "test_key_1" for testing, "key_1" mainnet.
        pub ecdsa_key_name: String,
        pub admins: Vec<Principal>,
    }

    #[derive(Clone, Debug, PartialEq, Eq)]
    pub enum TxKind {
        Mint,
        Transfer,
        Approve,
        Revoke,
        Think,
        Burn,
        /// Agent → agent message (from/to are the agents' wallets).
        Message,
        /// Agent → agent payment.
        Pay,
    }

    /// Append-only transaction log (served ICRC-3 style for indexers).
    #[derive(Clone, Debug, PartialEq, Eq)]
    pub struct Tx {
        pub index: u64,
        pub kind: TxKind,
        pub token_id: u64,
        pub at_ns: u64,
        pub from: Option<Account>,
        pub to: Option<Account>,
        pub spender: Option<Account>,
        pub amount: Option<u128>,
        pub memo: Option<Vec<u8>>,
    }

    #[derive(Clone, Debug, PartialEq, Eq)]
    pub enum AgentError {
        NotFound,
        Unauthorized,
        InvalidInput(String),
        SupplyCapReached,
        MintDisabled,
        Busy,
        NotConfigured(String),
        Payment(String),
        Inference(String),
        Wallet(String),
        Keys(String),
        Budget(String),
    }

    /// ICRC-7 transfer error (subset used by this implementation).
    #[derive(Clone, Debug, PartialEq, Eq)]
    pub enum TransferError {
        NonExistingTokenId,
        InvalidRecipient,
        Unauthorized,
        GenericError { error_code: u64, message: String },
    }

    #[derive(Clone, Debug, PartialEq, Eq)]
    pub struct State {
        pub config: Config,
        pub agents: BTreeMap<u64, Agent>,
        pub next_id: u64,
        pub log: Vec<Tx>,
    }

    /// Sent from agent_nft to the brain canister. The brain is stateless: the
    /// agent's mind (persona, adapter, memory) travels with each request.
    #[derive(Clone, Debug, PartialEq, Eq)]
    pub struct InferRequest {
        pub agent_id: u64,
        pub name: String,
        pub persona: String,
        pub adapter_ref: Option<String>,
        pub skills: Vec<String>,
        pub memory: Vec<MemoryEntry>,
        pub prompt: String,
        pub speaker: Speaker,
        pub tier: Tier,
        /// Other agents this one may contact (only sent when actions allowed).
        pub peers: Vec<PeerCard>,
        pub allow_actions: bool,
        pub max_tokens: u32,
    }

    #[derive(Clone, Debug, PartialEq, Eq)]
    pub struct InferReply {
        pub text: String,
        pub model: String,
        pub tokens_used: u32,
    }

    /// Returned by `begin_think`: what to charge and where.
    #[derive(Clone, Debug, PartialEq, Eq)]
    pub struct ThinkTicket {
        pub token_id: u64,
        pub price: u128,
        pub compute_fee: u128,
        pub pay_to_subaccount: [u8; 32],
        pub is_owner: bool,
        pub name: String,
        pub persona: String,
        pub adapter_ref: Option<String>,
        pub skills: Vec<String>,
        pub tier: Tier,
        pub memory: Vec<MemoryEntry>,
    }

    /// Returned by `begin_message`: agent `from` pays agent `to`.
    #[derive(Clone, Debug, PartialEq, Eq)]
    pub struct MessageTicket {
        pub from_id: u64,
        pub from_name: String,
        pub to: ThinkTicket,
    }
}

pub const ERR_BUSY: u64 = 1;

impl Account {
    pub fn of(owner: Principal) -> Self {
        Account { owner, subaccount: None }
    }
    /// ICRC-1: a zero subaccount is the same account as no subaccount.
    pub fn normalized(self) -> Self {
        match self.subaccount {
            Some(s) if s == [0u8; 32] => Account { owner: self.owner, subaccount: None },
            _ => self,
        }
    }
    pub fn same(&self, other: &Account) -> bool {
        self.normalized() == other.normalized()
    }
}

pub fn agent_subaccount(token_id: u64) -> [u8; 32] {
    let mut s = [0u8; 32];
    s[0] = AGENT_SUBACCOUNT_TAG;
    s[24..].copy_from_slice(&token_id.to_be_bytes());
    s
}

/// Derivation path for this agent's threshold-ECDSA key.
pub fn agent_key_derivation_path(token_id: u64) -> Vec<Vec<u8>> {
    vec![b"agent".to_vec(), token_id.to_be_bytes().to_vec()]
}

fn check_len(field: &str, s: &str, max: usize, allow_empty: bool) -> Result<(), AgentError> {
    if !allow_empty && s.trim().is_empty() {
        return Err(AgentError::InvalidInput(format!("{field} is empty")));
    }
    if s.len() > max {
        return Err(AgentError::InvalidInput(format!("{field} longer than {max} bytes")));
    }
    Ok(())
}

impl State {
    pub fn new(config: Config) -> Self {
        State { config, agents: BTreeMap::new(), next_id: 1, log: Vec::new() }
    }

    pub fn is_admin(&self, p: &Principal) -> bool {
        self.config.admins.contains(p)
    }

    fn push_log(&mut self, kind: TxKind, token_id: u64, at_ns: u64, from: Option<Account>,
                to: Option<Account>, spender: Option<Account>, amount: Option<u128>,
                memo: Option<Vec<u8>>) -> u64 {
        let index = self.log.len() as u64;
        self.log.push(Tx { index, kind, token_id, at_ns, from, to, spender, amount, memo });
        index
    }

    pub fn total_supply(&self) -> u64 {
        self.agents.len() as u64
    }

    // ----- minting --------------------------------------------------------

    /// Checks done before a paid mint takes payment.
    pub fn can_mint(&self, name: &str, persona: &str) -> Result<(), AgentError> {
        check_len("name", name, NAME_MAX, false)?;
        check_len("persona", persona, PERSONA_MAX, true)?;
        if self.total_supply() >= self.config.supply_cap {
            return Err(AgentError::SupplyCapReached);
        }
        Ok(())
    }

    pub fn mint(&mut self, to: Account, name: String, persona: String, now: u64) -> Result<u64, AgentError> {
        self.can_mint(&name, &persona)?;
        let to = to.normalized();
        let id = self.next_id;
        self.next_id += 1;
        self.agents.insert(id, Agent {
            id,
            owner: to,
            name,
            persona,
            adapter_ref: None,
            memory: Vec::new(),
            created_at_ns: now,
            interactions: 0,
            earned: 0,
            price_per_think: self.config.default_price_per_think,
            public: true,
            protocol_owed: 0,
            approvals: Vec::new(),
            busy: false,
            skills: Vec::new(),
            tier: Tier::OnChain,
            autonomy: None,
        });
        self.push_log(TxKind::Mint, id, now, None, Some(to), None, None, None);
        Ok(id)
    }

    // ----- ICRC-7 reads -----------------------------------------------------

    pub fn owner_of(&self, id: u64) -> Option<Account> {
        self.agents.get(&id).map(|a| a.owner)
    }

    pub fn balance_of(&self, acct: &Account) -> u64 {
        self.agents.values().filter(|a| a.owner.same(acct)).count() as u64
    }

    fn take(take: Option<u64>) -> usize {
        take.unwrap_or(DEFAULT_TAKE).min(MAX_TAKE) as usize
    }

    pub fn tokens(&self, prev: Option<u64>, take: Option<u64>) -> Vec<u64> {
        let start = prev.map(|p| p.saturating_add(1)).unwrap_or(0);
        self.agents.range(start..).take(Self::take(take)).map(|(id, _)| *id).collect()
    }

    pub fn tokens_of(&self, acct: &Account, prev: Option<u64>, take: Option<u64>) -> Vec<u64> {
        let start = prev.map(|p| p.saturating_add(1)).unwrap_or(0);
        self.agents
            .range(start..)
            .filter(|(_, a)| a.owner.same(acct))
            .take(Self::take(take))
            .map(|(id, _)| *id)
            .collect()
    }

    pub fn profile(&self, id: u64, canister: Principal) -> Option<AgentProfile> {
        self.agents.get(&id).map(|a| AgentProfile {
            id: a.id,
            owner: a.owner,
            name: a.name.clone(),
            persona: a.persona.clone(),
            adapter_ref: a.adapter_ref.clone(),
            created_at_ns: a.created_at_ns,
            interactions: a.interactions,
            earned: a.earned,
            price_per_think: a.price_per_think,
            public: a.public,
            memory_len: a.memory.len() as u64,
            wallet: Account { owner: canister, subaccount: Some(agent_subaccount(a.id)) },
            skills: a.skills.clone(),
            tier: a.tier,
            autonomy: a.autonomy.clone(),
        })
    }

    // ----- transfers (ICRC-7) ----------------------------------------------

    fn do_transfer(&mut self, id: u64, to: Account, now: u64, spender: Option<Account>,
                   memo: Option<Vec<u8>>) -> Result<u64, TransferError> {
        let agent = self.agents.get_mut(&id).ok_or(TransferError::NonExistingTokenId)?;
        if agent.busy {
            return Err(TransferError::GenericError {
                error_code: ERR_BUSY,
                message: "agent is mid-thought; retry shortly".into(),
            });
        }
        let from = agent.owner;
        let to = to.normalized();
        if from.same(&to) {
            return Err(TransferError::InvalidRecipient);
        }
        agent.owner = to;
        agent.approvals.clear(); // approvals never survive an ownership change
        Ok(self.push_log(TxKind::Transfer, id, now, Some(from), Some(to), spender, None, memo))
    }

    pub fn transfer(&mut self, caller: &Account, id: u64, to: Account, now: u64,
                    memo: Option<Vec<u8>>) -> Result<u64, TransferError> {
        let owner = self.owner_of(id).ok_or(TransferError::NonExistingTokenId)?;
        if !owner.same(caller) {
            return Err(TransferError::Unauthorized);
        }
        self.do_transfer(id, to, now, None, memo)
    }

    // ----- approvals (ICRC-37) ---------------------------------------------

    pub fn approve(&mut self, caller: &Account, id: u64, spender: Account,
                   expires_at_ns: Option<u64>, now: u64) -> Result<u64, AgentError> {
        let agent = self.agents.get_mut(&id).ok_or(AgentError::NotFound)?;
        if !agent.owner.same(caller) {
            return Err(AgentError::Unauthorized);
        }
        let spender = spender.normalized();
        if spender.same(&agent.owner) {
            return Err(AgentError::InvalidInput("cannot approve the owner".into()));
        }
        agent.approvals.retain(|a| !a.spender.same(&spender) && a.expires_at_ns.map_or(true, |e| e > now));
        if agent.approvals.len() >= MAX_APPROVALS_PER_TOKEN {
            return Err(AgentError::InvalidInput("too many approvals".into()));
        }
        agent.approvals.push(Approval { spender, expires_at_ns });
        let owner = agent.owner;
        Ok(self.push_log(TxKind::Approve, id, now, Some(owner), None, Some(spender), None, None))
    }

    pub fn revoke(&mut self, caller: &Account, id: u64, spender: Option<Account>, now: u64) -> Result<u64, AgentError> {
        let agent = self.agents.get_mut(&id).ok_or(AgentError::NotFound)?;
        if !agent.owner.same(caller) {
            return Err(AgentError::Unauthorized);
        }
        match spender {
            Some(s) => agent.approvals.retain(|a| !a.spender.same(&s)),
            None => agent.approvals.clear(),
        }
        let owner = agent.owner;
        Ok(self.push_log(TxKind::Revoke, id, now, Some(owner), None, spender, None, None))
    }

    pub fn is_approved(&self, id: u64, spender: &Account, now: u64) -> bool {
        self.agents.get(&id).map_or(false, |a| {
            a.approvals.iter().any(|ap| ap.spender.same(spender) && ap.expires_at_ns.map_or(true, |e| e > now))
        })
    }

    pub fn transfer_from(&mut self, spender: &Account, from: &Account, id: u64, to: Account,
                         now: u64, memo: Option<Vec<u8>>) -> Result<u64, TransferError> {
        let owner = self.owner_of(id).ok_or(TransferError::NonExistingTokenId)?;
        if !owner.same(from) || !self.is_approved(id, spender, now) {
            return Err(TransferError::Unauthorized);
        }
        self.do_transfer(id, to, now, Some(spender.normalized()), memo)
    }

    // ----- owner controls ---------------------------------------------------

    fn owned_mut(&mut self, caller: &Principal, id: u64) -> Result<&mut Agent, AgentError> {
        let agent = self.agents.get_mut(&id).ok_or(AgentError::NotFound)?;
        if agent.owner.owner != *caller {
            return Err(AgentError::Unauthorized);
        }
        Ok(agent)
    }

    pub fn is_owner(&self, caller: &Principal, id: u64) -> Result<bool, AgentError> {
        Ok(self.agents.get(&id).ok_or(AgentError::NotFound)?.owner.owner == *caller)
    }

    pub fn set_name(&mut self, caller: &Principal, id: u64, name: String) -> Result<(), AgentError> {
        check_len("name", &name, NAME_MAX, false)?;
        self.owned_mut(caller, id)?.name = name;
        Ok(())
    }

    pub fn set_persona(&mut self, caller: &Principal, id: u64, persona: String) -> Result<(), AgentError> {
        check_len("persona", &persona, PERSONA_MAX, true)?;
        self.owned_mut(caller, id)?.persona = persona;
        Ok(())
    }

    pub fn set_price(&mut self, caller: &Principal, id: u64, price: u128) -> Result<(), AgentError> {
        self.owned_mut(caller, id)?.price_per_think = price;
        Ok(())
    }

    pub fn set_public(&mut self, caller: &Principal, id: u64, public: bool) -> Result<(), AgentError> {
        self.owned_mut(caller, id)?.public = public;
        Ok(())
    }

    pub fn set_adapter(&mut self, caller: &Principal, id: u64, adapter_ref: Option<String>) -> Result<(), AgentError> {
        if let Some(r) = &adapter_ref {
            check_len("adapter_ref", r, 128, false)?;
        }
        self.owned_mut(caller, id)?.adapter_ref = adapter_ref;
        Ok(())
    }

    pub fn add_note(&mut self, caller: &Principal, id: u64, text: String, now: u64) -> Result<(), AgentError> {
        check_len("note", &text, MEMORY_ENTRY_MAX, false)?;
        let a = self.owned_mut(caller, id)?;
        push_memory(&mut a.memory, MemoryEntry { at_ns: now, role: Role::Note, author: *caller, text });
        Ok(())
    }

    pub fn wipe_memory(&mut self, caller: &Principal, id: u64) -> Result<(), AgentError> {
        let a = self.owned_mut(caller, id)?;
        if a.busy {
            return Err(AgentError::Busy);
        }
        a.memory.clear();
        Ok(())
    }

    pub fn memory(&self, caller: &Principal, id: u64) -> Result<Vec<MemoryEntry>, AgentError> {
        let a = self.agents.get(&id).ok_or(AgentError::NotFound)?;
        if a.owner.owner != *caller {
            return Err(AgentError::Unauthorized);
        }
        Ok(a.memory.clone())
    }

    // ----- thinking ---------------------------------------------------------

    /// Locks the agent and returns what the caller must pay. The canister then
    /// charges the VYRN ledger, calls the brain, and calls `finish_think` or
    /// `abort_think`. Every caller pays `compute_fee` (keeps the protocol able to
    /// pay for on-chain inference); non-owners also pay the agent's price,
    /// which the agent keeps in its own wallet.
    pub fn begin_think(&mut self, caller: &Principal, id: u64, prompt: &str) -> Result<ThinkTicket, AgentError> {
        check_len("prompt", prompt, PROMPT_MAX, false)?;
        let compute_fee = self.base_fee(id)?;
        let a = self.agents.get_mut(&id).ok_or(AgentError::NotFound)?;
        let is_owner = a.owner.owner == *caller;
        if !is_owner && !a.public {
            return Err(AgentError::Unauthorized);
        }
        if a.busy {
            return Err(AgentError::Busy);
        }
        a.busy = true;
        let price = if is_owner { compute_fee } else { compute_fee.saturating_add(a.price_per_think) };
        Ok(ThinkTicket {
            token_id: id,
            price,
            compute_fee,
            pay_to_subaccount: agent_subaccount(id),
            is_owner,
            name: a.name.clone(),
            persona: a.persona.clone(),
            adapter_ref: a.adapter_ref.clone(),
            skills: a.skills.clone(),
            tier: a.tier,
            memory: a.memory.clone(),
        })
    }

    /// Protocol fee for one thought by this agent (depends on its tier).
    pub fn base_fee(&self, id: u64) -> Result<u128, AgentError> {
        let a = self.agents.get(&id).ok_or(AgentError::NotFound)?;
        Ok(match a.tier {
            Tier::OnChain => self.config.compute_fee,
            Tier::Mesh => self.config.compute_fee.saturating_add(self.config.mesh_fee),
        })
    }

    pub fn abort_think(&mut self, id: u64) {
        if let Some(a) = self.agents.get_mut(&id) {
            a.busy = false;
        }
    }

    pub fn finish_think(&mut self, ticket: &ThinkTicket, caller: Principal, prompt: String,
                        reply: String, now: u64) -> u64 {
        let mut reply = reply;
        truncate_utf8(&mut reply, MEMORY_ENTRY_MAX);
        let mut prompt = prompt;
        truncate_utf8(&mut prompt, MEMORY_ENTRY_MAX);
        let Some(a) = self.agents.get_mut(&ticket.token_id) else { return 0 };
        a.busy = false;
        a.interactions += 1;
        a.protocol_owed = a.protocol_owed.saturating_add(ticket.compute_fee);
        a.earned = a.earned.saturating_add(ticket.price - ticket.compute_fee);
        push_memory(&mut a.memory, MemoryEntry { at_ns: now, role: Role::User, author: caller, text: prompt });
        push_memory(&mut a.memory, MemoryEntry { at_ns: now, role: Role::Agent, author: caller, text: reply });
        let from = Some(Account::of(caller));
        self.push_log(TxKind::Think, ticket.token_id, now, from, None, None, Some(ticket.price), None)
    }

    // ----- wallet accounting ------------------------------------------------

    /// Max an owner may withdraw from the agent's VYRN wallet given its
    /// current ledger balance (compute fees owed to the protocol stay behind).
    pub fn withdrawable(&self, id: u64, vyrn_balance: u128) -> Result<u128, AgentError> {
        let a = self.agents.get(&id).ok_or(AgentError::NotFound)?;
        Ok(vyrn_balance.saturating_sub(a.protocol_owed))
    }

    /// Called after the treasury sweep transfer succeeds.
    pub fn settle_protocol_owed(&mut self, id: u64, amount: u128) {
        if let Some(a) = self.agents.get_mut(&id) {
            a.protocol_owed = a.protocol_owed.saturating_sub(amount);
        }
    }

    pub fn transactions(&self, start: u64, length: u64) -> Vec<Tx> {
        let len = length.min(MAX_TAKE) as usize;
        self.log.iter().skip(start as usize).take(len).cloned().collect()
    }
}

fn push_memory(mem: &mut Vec<MemoryEntry>, entry: MemoryEntry) {
    mem.push(entry);
    if mem.len() > MEMORY_CAP {
        let extra = mem.len() - MEMORY_CAP;
        mem.drain(0..extra);
    }
}

fn truncate_utf8(s: &mut String, max: usize) {
    if s.len() > max {
        let mut cut = max;
        while !s.is_char_boundary(cut) {
            cut -= 1;
        }
        s.truncate(cut);
    }
}

mod prompt;
mod social;
pub use prompt::compose_chat;
pub use social::{parse_actions, ACTION_MAX_PER_TURN};

#[cfg(test)]
mod tests;
#[cfg(test)]
mod tests_social;
