//! mining canister — the ONLY minting account of the VYRN ledger.
//!
//! Fair launch: the ledger is created with no initial balances and this
//! canister as minting account, so every VYRN in existence was created here by
//! the emission schedule in `mining_core`, for verified work.
//!
//! Funds layout on the VYRN ledger:
//!   (this canister, default account)   = minting account: transfers OUT mint,
//!                                         transfers IN burn
//!   (this canister, STAKE subaccount)  = all miner/validator stake

use std::cell::RefCell;
use std::time::Duration;

use candid::{CandidType, Deserialize, Nat, Principal};
use ic_cdk::{init, post_upgrade, pre_upgrade, query, update};
use icrc_ledger_types::icrc1::account::Account as LedgerAccount;
use icrc_ledger_types::icrc1::transfer::{Memo, TransferArg, TransferError};
use icrc_ledger_types::icrc2::transfer_from::{TransferFromArgs, TransferFromError};
use mining_core::{
    default_params, Account, EmissionInfo, EpochRecord, MiningError, Node, Params, Role, State,
};

const STAKE_SUB: [u8; 32] = {
    let mut s = [0u8; 32];
    s[0] = b'S';
    s
};
const TICK_SECS: u64 = 60;

#[derive(CandidType, Deserialize, Clone, Debug)]
struct Stable {
    state: State,
    vyrn_ledger: Option<Principal>,
    admins: Vec<Principal>,
    test_mode: bool,
}

thread_local! {
    static S: RefCell<Option<Stable>> = const { RefCell::new(None) };
}

fn with<R>(f: impl FnOnce(&Stable) -> R) -> R {
    S.with(|s| f(s.borrow().as_ref().expect("not initialised")))
}

fn with_mut<R>(f: impl FnOnce(&mut Stable) -> R) -> R {
    S.with(|s| f(s.borrow_mut().as_mut().expect("not initialised")))
}

#[derive(CandidType, Deserialize)]
pub struct MiningInit {
    /// None → default schedule (21M cap, hourly epochs, 4-year halving, dev 5% → 2.5% → 0).
    pub params: Option<Params>,
    pub dev_account: Account,
    pub admins: Vec<Principal>,
    /// Local testing only: enables `test_faucet`. Fixed at install; visible to all.
    pub test_mode: bool,
}

#[init]
fn init(args: MiningInit) {
    let now = ic_cdk::api::time();
    let params = args.params.unwrap_or_else(|| default_params(now));
    let state = State::new(params, args.dev_account).expect("invalid mining params");
    let mut admins = args.admins;
    if admins.is_empty() {
        admins.push(ic_cdk::caller());
    }
    S.with(|s| *s.borrow_mut() = Some(Stable { state, vyrn_ledger: None, admins, test_mode: args.test_mode }));
    start_timer();
}

#[pre_upgrade]
fn pre_upgrade() {
    let st = S.with(|s| s.borrow_mut().take()).expect("state");
    ic_cdk::storage::stable_save((st,)).expect("save");
}

#[post_upgrade]
fn post_upgrade() {
    let (st,): (Stable,) = ic_cdk::storage::stable_restore().expect("restore");
    S.with(|s| *s.borrow_mut() = Some(st));
    start_timer();
}

// ---------------------------------------------------------------------------
// Helpers
// ---------------------------------------------------------------------------

fn caller() -> Result<Principal, MiningError> {
    let c = ic_cdk::caller();
    if c == Principal::anonymous() { Err(MiningError::Unauthorized) } else { Ok(c) }
}

fn require_admin() -> Result<(), MiningError> {
    let c = caller()?;
    if with(|s| s.admins.contains(&c)) { Ok(()) } else { Err(MiningError::Unauthorized) }
}

fn now_epoch() -> u64 {
    with(|s| s.state.epoch_at(ic_cdk::api::time()))
}

fn ledger() -> Result<Principal, MiningError> {
    with(|s| s.vyrn_ledger).ok_or_else(|| MiningError::Ledger("VYRN ledger not set".into()))
}

fn nat_u128(n: &Nat) -> Result<u128, MiningError> {
    let d = n.0.to_u64_digits();
    match d.len() {
        0 => Ok(0),
        1 => Ok(d[0] as u128),
        2 => Ok(d[0] as u128 | ((d[1] as u128) << 64)),
        _ => Err(MiningError::InvalidInput("amount too large".into())),
    }
}

fn me(sub: Option<[u8; 32]>) -> LedgerAccount {
    LedgerAccount { owner: ic_cdk::id(), subaccount: sub }
}

async fn transfer(from_sub: Option<[u8; 32]>, to: LedgerAccount, amount: u128, memo: &[u8]) -> Result<Nat, MiningError> {
    let arg = TransferArg {
        from_subaccount: from_sub,
        to,
        fee: None,
        created_at_time: None,
        memo: Some(Memo::from(memo.to_vec())),
        amount: Nat::from(amount),
    };
    let (res,): (Result<Nat, TransferError>,) = ic_cdk::call(ledger()?, "icrc1_transfer", (arg,))
        .await
        .map_err(|(c, m)| MiningError::Ledger(format!("{c:?} {m}")))?;
    res.map_err(|e| MiningError::Ledger(format!("{e:?}")))
}

async fn ledger_fee() -> Result<u128, MiningError> {
    let (fee,): (Nat,) = ic_cdk::call(ledger()?, "icrc1_fee", ())
        .await
        .map_err(|(c, m)| MiningError::Ledger(format!("{c:?} {m}")))?;
    nat_u128(&fee)
}

/// Pull stake from the caller (they approved this canister via ICRC-2).
async fn pull_stake(from: Principal, amount: u128) -> Result<(), MiningError> {
    let arg = TransferFromArgs {
        spender_subaccount: None,
        from: LedgerAccount::from(from),
        to: me(Some(STAKE_SUB)),
        amount: Nat::from(amount),
        fee: None,
        memo: Some(Memo::from(b"stake".to_vec())),
        created_at_time: None,
    };
    let (res,): (Result<Nat, TransferFromError>,) = ic_cdk::call(ledger()?, "icrc2_transfer_from", (arg,))
        .await
        .map_err(|(c, m)| MiningError::Ledger(format!("{c:?} {m}")))?;
    res.map(|_| ()).map_err(|e| MiningError::Ledger(format!("{e:?}")))
}

// ---------------------------------------------------------------------------
// Admin / setup
// ---------------------------------------------------------------------------

/// One-time link to the VYRN ledger (which must list this canister as its minting account).
#[update]
fn set_vyrn_ledger(ledger: Principal) -> Result<(), MiningError> {
    require_admin()?;
    with_mut(|s| {
        if s.vyrn_ledger.is_some() {
            return Err(MiningError::InvalidInput("ledger already set".into()));
        }
        s.vyrn_ledger = Some(ledger);
        Ok(())
    })
}

/// Lower the dev share. Raising or extending it is impossible.
#[update]
fn lower_dev_schedule(bps_by_era: Vec<u16>) -> Result<(), MiningError> {
    require_admin()?;
    with_mut(|s| s.state.lower_dev_schedule(bps_by_era))
}

#[update]
async fn test_faucet(to: Principal, amount: Nat) -> Result<Nat, MiningError> {
    if !with(|s| s.test_mode) {
        return Err(MiningError::Unauthorized);
    }
    transfer(None, LedgerAccount::from(to), nat_u128(&amount)?, b"test-faucet").await
}

// ---------------------------------------------------------------------------
// Nodes
// ---------------------------------------------------------------------------

/// Join as a miner or validator. Approve this canister for `stake` + ledger fee first.
#[update]
async fn register(role: Role, stake: Nat, endpoint: String) -> Result<(), MiningError> {
    let c = caller()?;
    let stake = nat_u128(&stake)?;
    with(|s| s.state.can_register(&c, role, stake))?;
    if stake > 0 {
        // Launch can run with zero minimum stake (nobody holds VYRN yet).
        pull_stake(c, stake).await?;
    }
    let epoch = now_epoch();
    if let Err(e) = with_mut(|s| s.state.register(c, role, stake, endpoint, epoch)) {
        if stake == 0 {
            return Err(e);
        }
        // Refund if something changed while the payment was in flight.
        let fee = ledger_fee().await.unwrap_or(0);
        if stake > fee {
            let _ = transfer(Some(STAKE_SUB), LedgerAccount::from(c), stake - fee, b"refund").await;
        }
        return Err(e);
    }
    Ok(())
}

#[update]
async fn add_stake(amount: Nat) -> Result<(), MiningError> {
    let c = caller()?;
    let amount = nat_u128(&amount)?;
    with(|s| s.state.nodes.get(&c).map(|_| ())).ok_or(MiningError::NotRegistered)?;
    pull_stake(c, amount).await?;
    with_mut(|s| s.state.add_stake(&c, amount))
}

#[update]
fn unbond(amount: Nat) -> Result<(), MiningError> {
    let c = caller()?;
    let amount = nat_u128(&amount)?;
    let epoch = now_epoch();
    with_mut(|s| s.state.unbond(&c, amount, epoch))
}

#[update]
async fn withdraw_unbonded() -> Result<Nat, MiningError> {
    let c = caller()?;
    let epoch = now_epoch();
    let amount = with_mut(|s| s.state.take_unbonded(&c, epoch))?;
    let fee = ledger_fee().await?;
    match transfer(Some(STAKE_SUB), LedgerAccount::from(c), amount.saturating_sub(fee), b"unstake").await {
        Ok(b) => Ok(b),
        Err(e) => {
            with_mut(|s| s.state.restore_unbonded(&c, amount));
            Err(e)
        }
    }
}

// ---------------------------------------------------------------------------
// Work
// ---------------------------------------------------------------------------

/// Validators report verified work for a finished epoch and flag miners that
/// failed spot-checks.
#[update]
fn submit_report(epoch: u64, units: Vec<(Principal, u64)>, failed: Vec<Principal>) -> Result<(), MiningError> {
    let c = caller()?;
    let now = now_epoch();
    with_mut(|s| s.state.submit_report(c, epoch, now, units, failed))
}

/// Finalize the next epoch (anyone may call; the timer also does it).
#[update]
async fn finalize_next() -> Result<EpochRecord, MiningError> {
    let now = now_epoch();
    let rec = with_mut(|s| {
        let e = s.state.next_epoch_to_finalize;
        s.state.finalize(e, now)
    })?;
    burn_pending().await;
    Ok(rec)
}

async fn burn_pending() {
    let amount = with_mut(|s| s.state.take_pending_burn());
    if amount == 0 {
        return;
    }
    // A transfer into the minting account is a burn.
    match transfer(Some(STAKE_SUB), me(None), amount, b"slash-burn").await {
        Ok(_) => with_mut(|s| s.state.burn_done(amount)),
        Err(_) => with_mut(|s| s.state.burn_failed(amount)),
    }
}

/// Mint your accrued rewards to yourself. Pass the subaccount the rewards
/// accrued to (None for miners/validators; the dev fund uses its configured one).
#[update]
async fn claim(subaccount: Option<[u8; 32]>) -> Result<Nat, MiningError> {
    let c = caller()?;
    let acct = Account { owner: c, subaccount };
    let amount = with_mut(|s| s.state.take_claim(&acct));
    if amount == 0 {
        return Err(MiningError::InvalidInput("nothing to claim".into()));
    }
    // Transfers out of the minting account are mints (no fee charged).
    match transfer(None, LedgerAccount { owner: c, subaccount }, amount, b"reward").await {
        Ok(b) => Ok(b),
        Err(e) => {
            with_mut(|s| s.state.restore_claim(acct, amount));
            Err(e)
        }
    }
}

fn start_timer() {
    ic_cdk_timers::set_timer_interval(Duration::from_secs(TICK_SECS), || {
        ic_cdk::spawn(async {
            // Catch up a few epochs per tick; stops at the first not-ready one.
            for _ in 0..4 {
                if finalize_next().await.is_err() {
                    break;
                }
            }
        });
    });
}

// ---------------------------------------------------------------------------
// Reads
// ---------------------------------------------------------------------------

#[derive(CandidType, Deserialize)]
pub struct FairLaunchInfo {
    pub emission: EmissionInfo,
    pub dev_bps_by_era: Vec<u16>,
    pub dev_account: Account,
    pub validator_bps: u16,
    pub test_mode: bool,
    pub vyrn_ledger: Option<Principal>,
}

#[query]
fn fair_launch_info() -> FairLaunchInfo {
    with(|s| FairLaunchInfo {
        emission: s.state.info(ic_cdk::api::time()),
        dev_bps_by_era: s.state.params.dev_bps_by_era.clone(),
        dev_account: s.state.dev_account,
        validator_bps: s.state.params.validator_bps,
        test_mode: s.test_mode,
        vyrn_ledger: s.vyrn_ledger,
    })
}

#[query]
fn params() -> Params {
    with(|s| s.state.params.clone())
}

#[query]
fn get_node(p: Principal) -> Option<Node> {
    with(|s| s.state.nodes.get(&p).cloned())
}

#[query]
fn list_nodes(role: Option<Role>, active_only: bool) -> Vec<Node> {
    with(|s| {
        s.state
            .nodes
            .values()
            .filter(|n| role.map_or(true, |r| n.role == r) && (!active_only || n.active))
            .cloned()
            .collect()
    })
}

#[query]
fn get_epoch(epoch: u64) -> Option<EpochRecord> {
    with(|s| s.state.epochs.get(&epoch).cloned())
}

#[query]
fn accrued(account: Account) -> Nat {
    Nat::from(with(|s| s.state.accrued.get(&account).copied().unwrap_or(0)))
}

#[query]
fn current_epoch() -> u64 {
    now_epoch()
}

ic_cdk::export_candid!();
