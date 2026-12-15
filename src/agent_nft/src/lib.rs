//! agent_nft canister: an ICRC-7 collection where every token is an AI agent.
//!
//! Per agent:
//!   * mind    — persona, adapter ref, rolling memory (travels with the token)
//!   * wallet  — ICRC-1 account (this canister + agent subaccount); holds VYRN
//!               or ANY ICRC-1 token; the owner can withdraw
//!   * keys    — threshold-ECDSA secp256k1 key derived from the token id, so
//!               each agent has its own Ethereum/Bitcoin-compatible identity
//!   * thinking — `think` charges VYRN (ICRC-2), calls the on-chain brain
//!               canister, stores the exchange in memory
//!
//! Standards: ICRC-7 (NFT), ICRC-37 (approvals, subset), ICRC-10, plus an
//! ICRC-3-style transaction log for indexers and marketplaces.

use std::cell::{Cell, RefCell};

use agent_core::{
    agent_key_derivation_path, agent_subaccount, Account, AgentError, AgentProfile, Config,
    InferReply, InferRequest, MemoryEntry, State, TransferError, Tx,
};

mod social;
use candid::{CandidType, Deserialize, Nat, Principal};
use ic_cdk::api::management_canister::ecdsa::{
    ecdsa_public_key, sign_with_ecdsa, EcdsaCurve, EcdsaKeyId, EcdsaPublicKeyArgument,
    SignWithEcdsaArgument,
};
use ic_cdk::{init, post_upgrade, pre_upgrade, query, update};
use icrc_ledger_types::icrc1::account::Account as LedgerAccount;
use icrc_ledger_types::icrc1::transfer::{Memo, TransferArg, TransferError as LedgerTransferError};
use icrc_ledger_types::icrc2::transfer_from::{TransferFromArgs, TransferFromError};

const MAX_BATCH: usize = 50;
pub(crate) const MAX_TOKENS_PER_THOUGHT: u32 = 256;

thread_local! {
    static STATE: RefCell<Option<State>> = const { RefCell::new(None) };
    /// Paid mints in flight; reserves supply so payment never outruns the cap.
    static PENDING_MINTS: Cell<u64> = const { Cell::new(0) };
}

pub(crate) fn with<R>(f: impl FnOnce(&State) -> R) -> R {
    STATE.with(|s| f(s.borrow().as_ref().expect("state not initialised")))
}

pub(crate) fn with_mut<R>(f: impl FnOnce(&mut State) -> R) -> R {
    STATE.with(|s| f(s.borrow_mut().as_mut().expect("state not initialised")))
}

// ---------------------------------------------------------------------------
// Lifecycle
// ---------------------------------------------------------------------------

#[derive(CandidType, Deserialize)]
pub struct InitArgs {
    pub config: Config,
}

#[init]
fn init(args: InitArgs) {
    let mut config = args.config;
    if config.admins.is_empty() {
        config.admins.push(ic_cdk::caller());
    }
    STATE.with(|s| *s.borrow_mut() = Some(State::new(config)));
    social::start_autonomy_timer();
}

#[pre_upgrade]
fn pre_upgrade() {
    let state = STATE.with(|s| s.borrow_mut().take()).expect("state");
    ic_cdk::storage::stable_save((state,)).expect("failed to save state");
}

#[post_upgrade]
fn post_upgrade() {
    let (state,): (State,) = ic_cdk::storage::stable_restore().expect("failed to restore state");
    STATE.with(|s| *s.borrow_mut() = Some(state));
    social::start_autonomy_timer();
}

// ---------------------------------------------------------------------------
// Helpers
// ---------------------------------------------------------------------------

pub(crate) fn caller_checked() -> Result<Principal, AgentError> {
    let c = ic_cdk::caller();
    if c == Principal::anonymous() {
        return Err(AgentError::Unauthorized);
    }
    Ok(c)
}

pub(crate) fn now() -> u64 {
    ic_cdk::api::time()
}

pub(crate) fn nat_u64(n: &Nat) -> Option<u64> {
    let d = n.0.to_u64_digits();
    match d.len() {
        0 => Some(0),
        1 => Some(d[0]),
        _ => None,
    }
}

pub(crate) fn nat_u128(n: &Nat) -> Option<u128> {
    let d = n.0.to_u64_digits();
    match d.len() {
        0 => Some(0),
        1 => Some(d[0] as u128),
        2 => Some(d[0] as u128 | ((d[1] as u128) << 64)),
        _ => None,
    }
}

pub(crate) fn id_of(n: &Nat) -> Result<u64, AgentError> {
    nat_u64(n).ok_or(AgentError::NotFound)
}

fn to_ledger(a: Account) -> LedgerAccount {
    LedgerAccount { owner: a.owner, subaccount: a.subaccount }
}

pub(crate) fn agent_wallet(id: u64) -> LedgerAccount {
    LedgerAccount { owner: ic_cdk::id(), subaccount: Some(agent_subaccount(id)) }
}

pub(crate) fn require_admin() -> Result<Principal, AgentError> {
    let c = caller_checked()?;
    if with(|s| s.is_admin(&c)) { Ok(c) } else { Err(AgentError::Unauthorized) }
}

pub(crate) fn vyrn_ledger() -> Result<Principal, AgentError> {
    with(|s| s.config.vyrn_ledger).ok_or_else(|| AgentError::NotConfigured("vyrn_ledger".into()))
}

fn key_id() -> EcdsaKeyId {
    EcdsaKeyId { curve: EcdsaCurve::Secp256k1, name: with(|s| s.config.ecdsa_key_name.clone()) }
}

/// Clears the agent's busy flag on every exit path (including traps after an
/// await, which ic-cdk cleans up by dropping the future's locals).
pub(crate) struct AgentLock(u64);

impl AgentLock {
    pub(crate) fn acquire(id: u64) -> Result<Self, AgentError> {
        with_mut(|s| {
            let a = s.agents.get_mut(&id).ok_or(AgentError::NotFound)?;
            if a.busy {
                return Err(AgentError::Busy);
            }
            a.busy = true;
            Ok(AgentLock(id))
        })
    }
    /// For a lock already taken by `State::begin_think`.
    pub(crate) fn adopt(id: u64) -> Self {
        AgentLock(id)
    }
}

impl Drop for AgentLock {
    fn drop(&mut self) {
        let id = self.0;
        STATE.with(|s| {
            if let Some(st) = s.borrow_mut().as_mut() {
                st.abort_think(id);
            }
        });
    }
}

// ---------------------------------------------------------------------------
// Ledger calls (standard ICRC-1 / ICRC-2 — works with any compliant ledger)
// ---------------------------------------------------------------------------

pub(crate) async fn ledger_fee(ledger: Principal) -> Result<u128, String> {
    let (fee,): (Nat,) = ic_cdk::call(ledger, "icrc1_fee", ())
        .await
        .map_err(|(c, m)| format!("icrc1_fee failed: {c:?} {m}"))?;
    nat_u128(&fee).ok_or_else(|| "fee overflow".to_string())
}

pub(crate) async fn ledger_balance(ledger: Principal, acct: LedgerAccount) -> Result<u128, String> {
    let (bal,): (Nat,) = ic_cdk::call(ledger, "icrc1_balance_of", (acct,))
        .await
        .map_err(|(c, m)| format!("icrc1_balance_of failed: {c:?} {m}"))?;
    nat_u128(&bal).ok_or_else(|| "balance overflow".to_string())
}

pub(crate) async fn ledger_transfer(ledger: Principal, from_subaccount: Option<[u8; 32]>, to: LedgerAccount,
                         amount: u128, memo: &[u8]) -> Result<Nat, String> {
    let arg = TransferArg {
        from_subaccount,
        to,
        fee: None,
        created_at_time: None,
        memo: Some(Memo::from(memo.to_vec())),
        amount: Nat::from(amount),
    };
    let (res,): (Result<Nat, LedgerTransferError>,) = ic_cdk::call(ledger, "icrc1_transfer", (arg,))
        .await
        .map_err(|(c, m)| format!("icrc1_transfer call failed: {c:?} {m}"))?;
    res.map_err(|e| format!("{e:?}"))
}

async fn ledger_transfer_from(ledger: Principal, from: LedgerAccount, to: LedgerAccount,
                              amount: u128, memo: &[u8]) -> Result<Nat, String> {
    let arg = TransferFromArgs {
        spender_subaccount: None,
        from,
        to,
        amount: Nat::from(amount),
        fee: None,
        memo: Some(Memo::from(memo.to_vec())),
        created_at_time: None,
    };
    let (res,): (Result<Nat, TransferFromError>,) = ic_cdk::call(ledger, "icrc2_transfer_from", (arg,))
        .await
        .map_err(|(c, m)| format!("icrc2_transfer_from call failed: {c:?} {m}"))?;
    res.map_err(|e| format!("{e:?}"))
}

/// Calls the brain canister.
pub(crate) async fn call_brain(brain: Principal, req: InferRequest) -> Result<InferReply, String> {
    let call: Result<(Result<InferReply, String>,), _> = ic_cdk::call(brain, "infer", (req,)).await;
    match call {
        Ok((Ok(r),)) => Ok(r),
        Ok((Err(e),)) => Err(e),
        Err((c, m)) => Err(format!("brain call failed: {c:?} {m}")),
    }
}

pub(crate) fn brain_id() -> Result<Principal, AgentError> {
    with(|s| s.config.brain).ok_or_else(|| AgentError::NotConfigured("brain".into()))
}

// ---------------------------------------------------------------------------
// Minting
// ---------------------------------------------------------------------------

/// Self-mint a new agent, paying `mint_price` VYRN to the treasury.
/// Caller must first `icrc2_approve` this canister for mint_price + ledger fee.
#[update]
async fn mint_agent(name: String, persona: String) -> Result<Nat, AgentError> {
    let caller = caller_checked()?;
    let (enabled, price, treasury) = with(|s| (s.config.mint_enabled, s.config.mint_price, s.config.treasury));
    if !enabled {
        return Err(AgentError::MintDisabled);
    }
    with(|s| s.can_mint(&name, &persona))?;
    let reserved = with(|s| s.total_supply()) + PENDING_MINTS.with(|p| p.get());
    if reserved >= with(|s| s.config.supply_cap) {
        return Err(AgentError::SupplyCapReached);
    }
    PENDING_MINTS.with(|p| p.set(p.get() + 1));
    let paid = if price > 0 {
        let ledger = vyrn_ledger();
        match ledger {
            Ok(l) => ledger_transfer_from(l, LedgerAccount::from(caller), to_ledger(treasury), price, b"mint")
                .await
                .map_err(AgentError::Payment),
            Err(e) => Err(e),
        }
    } else {
        Ok(Nat::from(0u8))
    };
    PENDING_MINTS.with(|p| p.set(p.get() - 1));
    paid?;
    with_mut(|s| s.mint(Account::of(caller), name, persona, now())).map(Nat::from)
}

/// Admin mint (airdrops, team allocation, genesis agents). Free.
#[update]
fn admin_mint(to: Account, name: String, persona: String) -> Result<Nat, AgentError> {
    require_admin()?;
    let pending = PENDING_MINTS.with(|p| p.get());
    if with(|s| s.total_supply()) + pending >= with(|s| s.config.supply_cap) {
        return Err(AgentError::SupplyCapReached);
    }
    with_mut(|s| s.mint(to, name, persona, now())).map(Nat::from)
}

// ---------------------------------------------------------------------------
// Thinking
// ---------------------------------------------------------------------------

#[derive(CandidType, Deserialize, Clone, Debug)]
pub struct ThinkReply {
    pub text: String,
    pub model: String,
    pub tokens_used: u32,
    pub paid: Nat,
    pub tx_index: u64,
}

/// Talk to an agent. Price = compute_fee (+ the agent's price if you are not
/// the owner). Approve this canister on the VYRN ledger for price + ledger fee
/// first. If inference fails you are refunded (minus the ledger fee).
#[update]
async fn think(token_id: Nat, prompt: String) -> Result<ThinkReply, AgentError> {
    let caller = caller_checked()?;
    let id = id_of(&token_id)?;
    let ledger = vyrn_ledger()?;
    let brain = with(|s| s.config.brain).ok_or_else(|| AgentError::NotConfigured("brain".into()))?;

    let ticket = with_mut(|s| s.begin_think(&caller, id, &prompt))?;
    let _lock = AgentLock::adopt(id);

    if ticket.price > 0 {
        ledger_transfer_from(ledger, LedgerAccount::from(caller), agent_wallet(id), ticket.price, b"think")
            .await
            .map_err(AgentError::Payment)?;
    }

    let req = InferRequest {
        agent_id: id,
        name: ticket.name.clone(),
        persona: ticket.persona.clone(),
        adapter_ref: ticket.adapter_ref.clone(),
        skills: ticket.skills.clone(),
        memory: ticket.memory.clone(),
        prompt: prompt.clone(),
        speaker: if ticket.is_owner { agent_core::Speaker::Owner } else { agent_core::Speaker::Human },
        tier: ticket.tier,
        peers: Vec::new(),
        allow_actions: false,
        max_tokens: MAX_TOKENS_PER_THOUGHT,
    };
    let result = call_brain(brain, req).await;

    match result {
        Ok(reply) => {
            let tx_index = with_mut(|s| s.finish_think(&ticket, caller, prompt, reply.text.clone(), now()));
            Ok(ThinkReply {
                text: reply.text,
                model: reply.model,
                tokens_used: reply.tokens_used,
                paid: Nat::from(ticket.price),
                tx_index,
            })
        }
        Err(e) => {
            if ticket.price > 0 {
                if let Ok(fee) = ledger_fee(ledger).await {
                    if ticket.price > fee {
                        let _ = ledger_transfer(ledger, Some(agent_subaccount(id)), LedgerAccount::from(caller),
                                                ticket.price - fee, b"refund").await;
                    }
                }
            }
            Err(AgentError::Inference(e))
        }
    }
}

// ---------------------------------------------------------------------------
// Agent wallet & keys
// ---------------------------------------------------------------------------

/// The agent's ICRC-1 wallet. Send any ICRC-1 token (VYRN, ICP, ckBTC, ckUSDC…)
/// here to fund the agent.
#[query]
fn agent_account(token_id: Nat) -> Result<Account, AgentError> {
    let id = id_of(&token_id)?;
    with(|s| s.owner_of(id)).ok_or(AgentError::NotFound)?;
    Ok(Account { owner: ic_cdk::id(), subaccount: Some(agent_subaccount(id)) })
}

/// Owner withdraws from the agent's wallet on any ICRC-1 ledger. On the VYRN
/// ledger, compute fees owed to the protocol stay behind.
#[update]
async fn agent_withdraw(token_id: Nat, ledger: Principal, to: Account, amount: Nat) -> Result<Nat, AgentError> {
    let caller = caller_checked()?;
    let id = id_of(&token_id)?;
    if !with(|s| s.is_owner(&caller, id))? {
        return Err(AgentError::Unauthorized);
    }
    let amount = nat_u128(&amount).ok_or_else(|| AgentError::InvalidInput("amount".into()))?;
    let _lock = AgentLock::acquire(id)?;
    if Some(ledger) == with(|s| s.config.vyrn_ledger) {
        let bal = ledger_balance(ledger, agent_wallet(id)).await.map_err(AgentError::Wallet)?;
        let fee = ledger_fee(ledger).await.map_err(AgentError::Wallet)?;
        let max = with(|s| s.withdrawable(id, bal))?;
        if amount.saturating_add(fee) > max {
            return Err(AgentError::Wallet(format!("withdrawable: {}", max.saturating_sub(fee))));
        }
    }
    ledger_transfer(ledger, Some(agent_subaccount(id)), to_ledger(to), amount, b"withdraw")
        .await
        .map_err(AgentError::Wallet)
}

/// Move compute fees an agent has collected into the protocol treasury.
/// Anyone may call it; funds can only go to the configured treasury.
#[update]
async fn sweep_protocol_fees(token_id: Nat) -> Result<Nat, AgentError> {
    caller_checked()?;
    let id = id_of(&token_id)?;
    let ledger = vyrn_ledger()?;
    let treasury = with(|s| s.config.treasury);
    let _lock = AgentLock::acquire(id)?;
    let owed = with(|s| s.agents.get(&id).map(|a| a.protocol_owed)).ok_or(AgentError::NotFound)?;
    let fee = ledger_fee(ledger).await.map_err(AgentError::Wallet)?;
    if owed <= fee {
        return Err(AgentError::Wallet("nothing worth sweeping yet".into()));
    }
    let block = ledger_transfer(ledger, Some(agent_subaccount(id)), to_ledger(treasury), owed - fee, b"sweep")
        .await
        .map_err(AgentError::Wallet)?;
    with_mut(|s| s.settle_protocol_owed(id, owed));
    Ok(block)
}

/// The agent's secp256k1 public key (SEC1 compressed). Clients derive the
/// agent's Ethereum address (keccak256 of the uncompressed key) or Bitcoin
/// address from it.
#[update]
async fn agent_public_key(token_id: Nat) -> Result<Vec<u8>, AgentError> {
    let id = id_of(&token_id)?;
    with(|s| s.owner_of(id)).ok_or(AgentError::NotFound)?;
    let (res,) = ecdsa_public_key(EcdsaPublicKeyArgument {
        canister_id: None,
        derivation_path: agent_key_derivation_path(id),
        key_id: key_id(),
    })
    .await
    .map_err(|(c, m)| AgentError::Keys(format!("{c:?} {m}")))?;
    Ok(res.public_key)
}

/// Owner asks the agent to sign a 32-byte hash (e.g. an Ethereum transaction
/// hash) with the agent's own key. Whoever owns the token controls the key.
#[update]
async fn agent_sign_hash(token_id: Nat, message_hash: Vec<u8>) -> Result<Vec<u8>, AgentError> {
    let caller = caller_checked()?;
    let id = id_of(&token_id)?;
    if !with(|s| s.is_owner(&caller, id))? {
        return Err(AgentError::Unauthorized);
    }
    if message_hash.len() != 32 {
        return Err(AgentError::InvalidInput("message_hash must be 32 bytes".into()));
    }
    let _lock = AgentLock::acquire(id)?; // cannot sign while the token is being transferred
    let (res,) = sign_with_ecdsa(SignWithEcdsaArgument {
        message_hash,
        derivation_path: agent_key_derivation_path(id),
        key_id: key_id(),
    })
    .await
    .map_err(|(c, m)| AgentError::Keys(format!("{c:?} {m}")))?;
    Ok(res.signature)
}

// ---------------------------------------------------------------------------
// Owner controls & reads
// ---------------------------------------------------------------------------

#[query]
fn get_agent(token_id: Nat) -> Result<AgentProfile, AgentError> {
    let id = id_of(&token_id)?;
    with(|s| s.profile(id, ic_cdk::id())).ok_or(AgentError::NotFound)
}

#[query]
fn get_memory(token_id: Nat) -> Result<Vec<MemoryEntry>, AgentError> {
    let caller = ic_cdk::caller();
    with(|s| s.memory(&caller, id_of(&token_id)?))
}

#[update]
fn set_name(token_id: Nat, name: String) -> Result<(), AgentError> {
    let c = caller_checked()?;
    with_mut(|s| s.set_name(&c, id_of(&token_id)?, name))
}

#[update]
fn set_persona(token_id: Nat, persona: String) -> Result<(), AgentError> {
    let c = caller_checked()?;
    with_mut(|s| s.set_persona(&c, id_of(&token_id)?, persona))
}

#[update]
fn set_price(token_id: Nat, price: Nat) -> Result<(), AgentError> {
    let c = caller_checked()?;
    let price = nat_u128(&price).ok_or_else(|| AgentError::InvalidInput("price".into()))?;
    with_mut(|s| s.set_price(&c, id_of(&token_id)?, price))
}

#[update]
fn set_public(token_id: Nat, public: bool) -> Result<(), AgentError> {
    let c = caller_checked()?;
    with_mut(|s| s.set_public(&c, id_of(&token_id)?, public))
}

#[update]
fn set_adapter(token_id: Nat, adapter_ref: Option<String>) -> Result<(), AgentError> {
    let c = caller_checked()?;
    with_mut(|s| s.set_adapter(&c, id_of(&token_id)?, adapter_ref))
}

#[update]
fn add_note(token_id: Nat, text: String) -> Result<(), AgentError> {
    let c = caller_checked()?;
    with_mut(|s| s.add_note(&c, id_of(&token_id)?, text, now()))
}

#[update]
fn wipe_memory(token_id: Nat) -> Result<(), AgentError> {
    let c = caller_checked()?;
    with_mut(|s| s.wipe_memory(&c, id_of(&token_id)?))
}

// ---------------------------------------------------------------------------
// Admin
// ---------------------------------------------------------------------------

#[query]
fn get_config() -> Config {
    with(|s| s.config.clone())
}

#[update]
fn set_config(config: Config) -> Result<(), AgentError> {
    require_admin()?;
    if config.admins.is_empty() {
        return Err(AgentError::InvalidInput("admins cannot be empty".into()));
    }
    if config.supply_cap < with(|s| s.total_supply()) {
        return Err(AgentError::InvalidInput("supply_cap below current supply".into()));
    }
    with_mut(|s| s.config = config);
    Ok(())
}

// ---------------------------------------------------------------------------
// ICRC-7
// ---------------------------------------------------------------------------

#[derive(CandidType, Deserialize, Clone, Debug)]
pub enum Value {
    Nat(Nat),
    Int(candid::Int),
    Text(String),
    Blob(Vec<u8>),
    Array(Vec<Value>),
    Map(Vec<(String, Value)>),
}

#[derive(CandidType, Deserialize, Clone, Debug)]
pub struct TransferArg7 {
    pub from_subaccount: Option<[u8; 32]>,
    pub to: Account,
    pub token_id: Nat,
    pub memo: Option<Vec<u8>>,
    pub created_at_time: Option<u64>,
}

#[derive(CandidType, Deserialize, Clone, Debug)]
pub struct Standard {
    pub name: String,
    pub url: String,
}

#[query]
fn icrc10_supported_standards() -> Vec<Standard> {
    vec![
        Standard { name: "ICRC-7".into(), url: "https://github.com/dfinity/ICRC/tree/main/ICRCs/ICRC-7".into() },
        Standard { name: "ICRC-10".into(), url: "https://github.com/dfinity/ICRC/tree/main/ICRCs/ICRC-10".into() },
        Standard { name: "ICRC-37".into(), url: "https://github.com/dfinity/ICRC/tree/main/ICRCs/ICRC-37".into() },
    ]
}

#[query]
fn icrc7_collection_metadata() -> Vec<(String, Value)> {
    with(|s| {
        vec![
            ("icrc7:name".into(), Value::Text(s.config.name.clone())),
            ("icrc7:symbol".into(), Value::Text(s.config.symbol.clone())),
            ("icrc7:description".into(), Value::Text(s.config.description.clone())),
            ("icrc7:total_supply".into(), Value::Nat(Nat::from(s.total_supply()))),
            ("icrc7:supply_cap".into(), Value::Nat(Nat::from(s.config.supply_cap))),
            ("icrc7:max_query_batch_size".into(), Value::Nat(Nat::from(MAX_BATCH as u64))),
            ("icrc7:max_update_batch_size".into(), Value::Nat(Nat::from(MAX_BATCH as u64))),
            ("agent:vyrn_ledger".into(), Value::Text(s.config.vyrn_ledger.map(|p| p.to_text()).unwrap_or_default())),
            ("agent:compute_fee".into(), Value::Nat(Nat::from(s.config.compute_fee))),
        ]
    })
}

#[query] fn icrc7_name() -> String { with(|s| s.config.name.clone()) }
#[query] fn icrc7_symbol() -> String { with(|s| s.config.symbol.clone()) }
#[query] fn icrc7_description() -> Option<String> { Some(with(|s| s.config.description.clone())) }
#[query] fn icrc7_logo() -> Option<String> { None }
#[query] fn icrc7_total_supply() -> Nat { Nat::from(with(|s| s.total_supply())) }
#[query] fn icrc7_supply_cap() -> Option<Nat> { Some(Nat::from(with(|s| s.config.supply_cap))) }
#[query] fn icrc7_max_query_batch_size() -> Option<Nat> { Some(Nat::from(MAX_BATCH as u64)) }
#[query] fn icrc7_max_update_batch_size() -> Option<Nat> { Some(Nat::from(MAX_BATCH as u64)) }
#[query] fn icrc7_default_take_value() -> Option<Nat> { Some(Nat::from(agent_core::DEFAULT_TAKE)) }
#[query] fn icrc7_max_take_value() -> Option<Nat> { Some(Nat::from(agent_core::MAX_TAKE)) }
#[query] fn icrc7_max_memo_size() -> Option<Nat> { Some(Nat::from(32u8)) }
#[query] fn icrc7_atomic_batch_transfers() -> Option<bool> { Some(false) }

#[query]
fn icrc7_token_metadata(ids: Vec<Nat>) -> Vec<Option<Vec<(String, Value)>>> {
    let me = ic_cdk::id();
    ids.iter().take(MAX_BATCH).map(|n| {
        nat_u64(n).and_then(|id| with(|s| s.profile(id, me))).map(|p| {
            vec![
                ("icrc7:name".into(), Value::Text(p.name)),
                ("icrc7:description".into(), Value::Text(p.persona)),
                ("agent:interactions".into(), Value::Nat(Nat::from(p.interactions))),
                ("agent:earned".into(), Value::Nat(Nat::from(p.earned))),
                ("agent:price_per_think".into(), Value::Nat(Nat::from(p.price_per_think))),
                ("agent:public".into(), Value::Text(p.public.to_string())),
                ("agent:memory_len".into(), Value::Nat(Nat::from(p.memory_len))),
                ("agent:wallet_subaccount".into(), Value::Blob(agent_subaccount(p.id).to_vec())),
                ("agent:created_at".into(), Value::Nat(Nat::from(p.created_at_ns))),
            ]
        })
    }).collect()
}

#[query]
fn icrc7_owner_of(ids: Vec<Nat>) -> Vec<Option<Account>> {
    ids.iter().take(MAX_BATCH).map(|n| nat_u64(n).and_then(|id| with(|s| s.owner_of(id)))).collect()
}

#[query]
fn icrc7_balance_of(accounts: Vec<Account>) -> Vec<Nat> {
    accounts.iter().take(MAX_BATCH).map(|a| Nat::from(with(|s| s.balance_of(a)))).collect()
}

#[query]
fn icrc7_tokens(prev: Option<Nat>, take: Option<Nat>) -> Vec<Nat> {
    let prev = prev.as_ref().and_then(nat_u64);
    let take = take.as_ref().and_then(nat_u64);
    with(|s| s.tokens(prev, take)).into_iter().map(Nat::from).collect()
}

#[query]
fn icrc7_tokens_of(account: Account, prev: Option<Nat>, take: Option<Nat>) -> Vec<Nat> {
    let prev = prev.as_ref().and_then(nat_u64);
    let take = take.as_ref().and_then(nat_u64);
    with(|s| s.tokens_of(&account, prev, take)).into_iter().map(Nat::from).collect()
}

#[update]
fn icrc7_transfer(args: Vec<TransferArg7>) -> Vec<Option<Result<Nat, TransferError>>> {
    let caller = ic_cdk::caller();
    if caller == Principal::anonymous() {
        return args.iter().map(|_| Some(Err(TransferError::Unauthorized))).collect();
    }
    let t = now();
    args.into_iter().take(MAX_BATCH).map(|a| {
        let from = Account { owner: caller, subaccount: a.from_subaccount };
        let res = match nat_u64(&a.token_id) {
            None => Err(TransferError::NonExistingTokenId),
            Some(id) => with_mut(|s| s.transfer(&from, id, a.to, t, a.memo)).map(Nat::from),
        };
        Some(res)
    }).collect()
}

// ---------------------------------------------------------------------------
// ICRC-37 (approvals; subset: approve_tokens, revoke_token_approvals,
// is_approved, transfer_from)
// ---------------------------------------------------------------------------

#[derive(CandidType, Deserialize, Clone, Debug)]
pub struct ApprovalInfo {
    pub spender: Account,
    pub from_subaccount: Option<[u8; 32]>,
    pub expires_at: Option<u64>,
    pub memo: Option<Vec<u8>>,
    pub created_at_time: Option<u64>,
}

#[derive(CandidType, Deserialize, Clone, Debug)]
pub struct ApproveTokenArg {
    pub token_id: Nat,
    pub approval_info: ApprovalInfo,
}

#[derive(CandidType, Deserialize, Clone, Debug)]
pub enum ApproveTokenError {
    InvalidSpender,
    Unauthorized,
    NonExistingTokenId,
    GenericError { error_code: Nat, message: String },
}

fn map_approve_err(e: AgentError) -> ApproveTokenError {
    match e {
        AgentError::NotFound => ApproveTokenError::NonExistingTokenId,
        AgentError::Unauthorized => ApproveTokenError::Unauthorized,
        AgentError::InvalidInput(m) if m.contains("owner") => ApproveTokenError::InvalidSpender,
        other => ApproveTokenError::GenericError { error_code: Nat::from(0u8), message: format!("{other:?}") },
    }
}

#[update]
fn icrc37_approve_tokens(args: Vec<ApproveTokenArg>) -> Vec<Option<Result<Nat, ApproveTokenError>>> {
    let caller = ic_cdk::caller();
    let t = now();
    args.into_iter().take(MAX_BATCH).map(|a| {
        if caller == Principal::anonymous() {
            return Some(Err(ApproveTokenError::Unauthorized));
        }
        let from = Account { owner: caller, subaccount: a.approval_info.from_subaccount };
        let res = match nat_u64(&a.token_id) {
            None => Err(ApproveTokenError::NonExistingTokenId),
            Some(id) => with_mut(|s| s.approve(&from, id, a.approval_info.spender, a.approval_info.expires_at, t))
                .map(Nat::from)
                .map_err(map_approve_err),
        };
        Some(res)
    }).collect()
}

#[derive(CandidType, Deserialize, Clone, Debug)]
pub struct RevokeTokenApprovalArg {
    pub spender: Option<Account>,
    pub from_subaccount: Option<[u8; 32]>,
    pub token_id: Nat,
    pub memo: Option<Vec<u8>>,
    pub created_at_time: Option<u64>,
}

#[update]
fn icrc37_revoke_token_approvals(args: Vec<RevokeTokenApprovalArg>) -> Vec<Option<Result<Nat, ApproveTokenError>>> {
    let caller = ic_cdk::caller();
    let t = now();
    args.into_iter().take(MAX_BATCH).map(|a| {
        let from = Account { owner: caller, subaccount: a.from_subaccount };
        let res = match nat_u64(&a.token_id) {
            None => Err(ApproveTokenError::NonExistingTokenId),
            Some(id) => with_mut(|s| s.revoke(&from, id, a.spender, t)).map(Nat::from).map_err(map_approve_err),
        };
        Some(res)
    }).collect()
}

#[derive(CandidType, Deserialize, Clone, Debug)]
pub struct IsApprovedArg {
    pub spender: Account,
    pub from_subaccount: Option<[u8; 32]>,
    pub token_id: Nat,
}

#[query]
fn icrc37_is_approved(args: Vec<IsApprovedArg>) -> Vec<bool> {
    let t = now();
    args.iter().take(MAX_BATCH).map(|a| {
        nat_u64(&a.token_id).map_or(false, |id| with(|s| s.is_approved(id, &a.spender, t)))
    }).collect()
}

#[derive(CandidType, Deserialize, Clone, Debug)]
pub struct TransferFromArg37 {
    pub spender_subaccount: Option<[u8; 32]>,
    pub from: Account,
    pub to: Account,
    pub token_id: Nat,
    pub memo: Option<Vec<u8>>,
    pub created_at_time: Option<u64>,
}

#[update]
fn icrc37_transfer_from(args: Vec<TransferFromArg37>) -> Vec<Option<Result<Nat, TransferError>>> {
    let caller = ic_cdk::caller();
    let t = now();
    args.into_iter().take(MAX_BATCH).map(|a| {
        let spender = Account { owner: caller, subaccount: a.spender_subaccount };
        let res = match nat_u64(&a.token_id) {
            None => Err(TransferError::NonExistingTokenId),
            Some(id) => with_mut(|s| s.transfer_from(&spender, &a.from, id, a.to, t, a.memo)).map(Nat::from),
        };
        Some(res)
    }).collect()
}

// ---------------------------------------------------------------------------
// Transaction log for indexers / marketplaces
// ---------------------------------------------------------------------------

#[query]
fn get_transactions(start: u64, length: u64) -> Vec<Tx> {
    with(|s| s.transactions(start, length))
}

#[query]
fn transaction_count() -> u64 {
    with(|s| s.log.len() as u64)
}

ic_cdk::export_candid!();
