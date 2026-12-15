//! mining_core — how VYRN comes into existence.
//!
//! Fair launch: the ledger starts empty and this state machine (run by the
//! `mining` canister, the ledger's only minting account) is the only source of
//! new coins. Every epoch's reward is split between:
//!   * miners      — in proportion to verified work (median of validator reports)
//!   * validators  — who spot-check miners (Proof-of-Sampling style)
//!   * dev fund    — a small share that declines by era and then ends; it can be
//!                   lowered by governance but never raised (enforced here)
//! Nothing is minted for an epoch the network didn't actually work (no quorum),
//! including the dev share: developers earn only when miners do.

use std::collections::{BTreeMap, BTreeSet};

#[cfg(feature = "candid")]
pub use candid::Principal;

#[cfg(not(feature = "candid"))]
#[derive(Clone, Copy, Debug, PartialEq, Eq, PartialOrd, Ord, Hash)]
pub struct Principal(pub [u8; 8]);

macro_rules! types {
    ($($item:item)*) => {
        $(
            #[cfg_attr(feature = "candid", derive(candid::CandidType, serde::Deserialize))]
            $item
        )*
    };
}

pub const BPS: u128 = 10_000;
pub const NS_PER_SEC: u64 = 1_000_000_000;

types! {
    #[derive(Clone, Copy, Debug, PartialEq, Eq, PartialOrd, Ord)]
    pub struct Account {
        pub owner: Principal,
        pub subaccount: Option<[u8; 32]>,
    }

    #[derive(Clone, Debug, PartialEq, Eq)]
    pub struct Params {
        pub max_supply: u128,
        pub initial_epoch_reward: u128,
        pub halving_interval_epochs: u64,
        pub epoch_secs: u64,
        pub genesis_ns: u64,
        /// Dev share per era in basis points, e.g. [500, 250] = 5%, then 2.5%, then 0 forever.
        pub dev_bps_by_era: Vec<u16>,
        pub validator_bps: u16,
        pub min_miner_stake: u128,
        pub min_validator_stake: u128,
        pub unbonding_epochs: u64,
        /// Validator reports needed before an epoch pays out.
        pub report_quorum: u32,
        /// Share of a miner's stake burned when slashed.
        pub slash_bps: u16,
        /// Validators that must independently flag the same miner in an epoch.
        pub slash_quorum: u32,
        /// Upper bound on work units credited to one miner per epoch.
        pub max_units_per_miner: u64,
        /// Epochs after which an epoch without quorum can be closed unpaid.
        pub grace_epochs: u64,
    }

    #[derive(Clone, Copy, Debug, PartialEq, Eq)]
    pub enum Role { Miner, Validator }

    #[derive(Clone, Debug, PartialEq, Eq)]
    pub struct Node {
        pub principal: Principal,
        pub role: Role,
        pub stake: u128,
        pub unbonding: u128,
        pub unbonding_release_epoch: u64,
        pub active: bool,
        pub registered_epoch: u64,
        pub lifetime_units: u64,
        pub lifetime_rewards: u128,
        pub slashed_total: u128,
        /// Free-form endpoint/peer id so agents and validators can reach it.
        pub endpoint: String,
    }

    #[derive(Clone, Debug, PartialEq, Eq)]
    pub struct Report {
        pub validator: Principal,
        /// Verified work units (e.g. generated tokens that passed spot-checks).
        pub units: Vec<(Principal, u64)>,
        /// Miners caught returning wrong results in a challenge.
        pub failed: Vec<Principal>,
    }

    #[derive(Clone, Debug, PartialEq, Eq)]
    pub struct EpochRecord {
        pub epoch: u64,
        pub reward: u128,
        pub dev_amount: u128,
        pub validator_amount: u128,
        pub miner_amount: u128,
        /// Part of the scheduled reward that was never created.
        pub unminted: u128,
        pub reports: u32,
        pub miners_paid: u32,
        pub slashed: Vec<(Principal, u128)>,
    }

    #[derive(Clone, Debug, PartialEq, Eq)]
    pub enum MiningError {
        AlreadyRegistered,
        NotRegistered,
        NotValidator,
        StakeTooLow(u128),
        EpochNotOver,
        AlreadyFinalized,
        OutOfOrder(u64),
        NotReady(String),
        InvalidInput(String),
        Unauthorized,
        Ledger(String),
    }

    #[derive(Clone, Debug, PartialEq, Eq)]
    pub struct State {
        pub params: Params,
        pub dev_account: Account,
        pub nodes: BTreeMap<Principal, Node>,
        pub reports: BTreeMap<u64, BTreeMap<Principal, Report>>,
        pub epochs: BTreeMap<u64, EpochRecord>,
        pub accrued: BTreeMap<Account, u128>,
        pub next_epoch_to_finalize: u64,
        /// Total rewards committed (accrued or claimed). Never exceeds max_supply.
        pub committed: u128,
        pub claimed: u128,
        /// Slashed stake waiting to be burned on the ledger.
        pub pending_burn: u128,
        pub burned: u128,
    }

    #[derive(Clone, Debug, PartialEq, Eq)]
    pub struct EmissionInfo {
        pub current_epoch: u64,
        pub era: u64,
        pub epoch_reward: u128,
        pub dev_bps: u16,
        pub committed: u128,
        pub claimed: u128,
        pub burned: u128,
        pub max_supply: u128,
        pub next_halving_epoch: u64,
    }
}

impl Account {
    pub fn of(owner: Principal) -> Self {
        Account { owner, subaccount: None }
    }
}

/// Default schedule: 21M VYRN (8 decimals), hourly epochs, halving every ~4 years.
/// initial reward = max_supply / (2 * halving interval), so the geometric
/// series converges just below the cap.
pub fn default_params(genesis_ns: u64) -> Params {
    let max_supply: u128 = 21_000_000 * 100_000_000;
    let halving_interval_epochs: u64 = 35_064; // 4 * 365.25 * 24 hours
    Params {
        max_supply,
        initial_epoch_reward: max_supply / (2 * halving_interval_epochs as u128),
        halving_interval_epochs,
        epoch_secs: 3_600,
        genesis_ns,
        dev_bps_by_era: vec![500, 250],
        validator_bps: 1_000,
        min_miner_stake: 10 * 100_000_000,
        min_validator_stake: 100 * 100_000_000,
        unbonding_epochs: 24 * 7,
        report_quorum: 3,
        slash_bps: 2_000,
        slash_quorum: 2,
        max_units_per_miner: 50_000_000,
        grace_epochs: 24,
    }
}

fn median(mut v: Vec<u64>) -> u64 {
    if v.is_empty() {
        return 0;
    }
    v.sort_unstable();
    let n = v.len();
    if n % 2 == 1 { v[n / 2] } else { (v[n / 2 - 1] / 2) + (v[n / 2] / 2) + (v[n / 2 - 1] % 2 + v[n / 2] % 2) / 2 }
}

impl Params {
    pub fn validate(&self) -> Result<(), MiningError> {
        let bad = |m: &str| Err(MiningError::InvalidInput(m.into()));
        if self.halving_interval_epochs == 0 || self.epoch_secs == 0 {
            return bad("zero interval");
        }
        if self.initial_epoch_reward.saturating_mul(2 * self.halving_interval_epochs as u128) > self.max_supply {
            return bad("schedule would exceed max_supply");
        }
        let max_dev = self.dev_bps_by_era.iter().copied().max().unwrap_or(0) as u128;
        if max_dev + self.validator_bps as u128 > BPS / 2 {
            return bad("dev + validator share must leave miners at least 50%");
        }
        if self.slash_bps as u128 > BPS || self.report_quorum == 0 || self.slash_quorum == 0 {
            return bad("bad slash/quorum");
        }
        Ok(())
    }
}

impl State {
    pub fn new(params: Params, dev_account: Account) -> Result<Self, MiningError> {
        params.validate()?;
        Ok(State {
            params,
            dev_account,
            nodes: BTreeMap::new(),
            reports: BTreeMap::new(),
            epochs: BTreeMap::new(),
            accrued: BTreeMap::new(),
            next_epoch_to_finalize: 0,
            committed: 0,
            claimed: 0,
            pending_burn: 0,
            burned: 0,
        })
    }

    // ----- schedule -----------------------------------------------------------

    pub fn epoch_at(&self, now_ns: u64) -> u64 {
        now_ns.saturating_sub(self.params.genesis_ns) / (self.params.epoch_secs * NS_PER_SEC)
    }

    pub fn era(&self, epoch: u64) -> u64 {
        epoch / self.params.halving_interval_epochs
    }

    pub fn scheduled_reward(&self, epoch: u64) -> u128 {
        let era = self.era(epoch);
        if era >= 128 { 0 } else { self.params.initial_epoch_reward >> era }
    }

    pub fn dev_bps(&self, epoch: u64) -> u16 {
        self.params.dev_bps_by_era.get(self.era(epoch) as usize).copied().unwrap_or(0)
    }

    /// Governance may only lower the dev share, era by era. Never raise or extend.
    pub fn lower_dev_schedule(&mut self, new: Vec<u16>) -> Result<(), MiningError> {
        for (i, v) in new.iter().enumerate() {
            let cur = self.params.dev_bps_by_era.get(i).copied().unwrap_or(0);
            if *v > cur {
                return Err(MiningError::InvalidInput(format!("era {i}: {v} bps > current {cur} bps")));
            }
        }
        let mut new = new;
        new.truncate(self.params.dev_bps_by_era.len());
        self.params.dev_bps_by_era = new;
        Ok(())
    }

    pub fn info(&self, now_ns: u64) -> EmissionInfo {
        let e = self.epoch_at(now_ns);
        EmissionInfo {
            current_epoch: e,
            era: self.era(e),
            epoch_reward: self.scheduled_reward(e),
            dev_bps: self.dev_bps(e),
            committed: self.committed,
            claimed: self.claimed,
            burned: self.burned,
            max_supply: self.params.max_supply,
            next_halving_epoch: (self.era(e) + 1) * self.params.halving_interval_epochs,
        }
    }

    // ----- nodes & stake ----------------------------------------------------------

    fn min_stake(&self, role: Role) -> u128 {
        match role {
            Role::Miner => self.params.min_miner_stake,
            Role::Validator => self.params.min_validator_stake,
        }
    }

    /// Check before taking the stake payment.
    pub fn can_register(&self, p: &Principal, role: Role, stake: u128) -> Result<(), MiningError> {
        if self.nodes.get(p).map_or(false, |n| n.active) {
            return Err(MiningError::AlreadyRegistered);
        }
        let min = self.min_stake(role);
        if stake < min {
            return Err(MiningError::StakeTooLow(min));
        }
        Ok(())
    }

    pub fn register(&mut self, p: Principal, role: Role, stake: u128, endpoint: String, epoch: u64) -> Result<(), MiningError> {
        self.can_register(&p, role, stake)?;
        if endpoint.len() > 256 {
            return Err(MiningError::InvalidInput("endpoint too long".into()));
        }
        let node = self.nodes.entry(p).or_insert(Node {
            principal: p,
            role,
            stake: 0,
            unbonding: 0,
            unbonding_release_epoch: 0,
            active: false,
            registered_epoch: epoch,
            lifetime_units: 0,
            lifetime_rewards: 0,
            slashed_total: 0,
            endpoint: String::new(),
        });
        node.role = role;
        node.stake = node.stake.saturating_add(stake);
        node.active = true;
        node.registered_epoch = epoch;
        node.endpoint = endpoint;
        Ok(())
    }

    pub fn add_stake(&mut self, p: &Principal, amount: u128) -> Result<(), MiningError> {
        let n = self.nodes.get_mut(p).ok_or(MiningError::NotRegistered)?;
        n.stake = n.stake.saturating_add(amount);
        Ok(())
    }

    /// Start unbonding. Leaving less than the minimum deactivates the node,
    /// so the whole stake must be unbonded to leave.
    pub fn unbond(&mut self, p: &Principal, amount: u128, epoch: u64) -> Result<(), MiningError> {
        let min = self.nodes.get(p).map(|n| self.min_stake(n.role)).ok_or(MiningError::NotRegistered)?;
        let unbonding_epochs = self.params.unbonding_epochs;
        let n = self.nodes.get_mut(p).unwrap();
        if amount == 0 || amount > n.stake {
            return Err(MiningError::InvalidInput("bad amount".into()));
        }
        let left = n.stake - amount;
        if left != 0 && left < min {
            return Err(MiningError::InvalidInput(format!("leave 0 or at least {min} staked")));
        }
        n.stake = left;
        if left == 0 {
            n.active = false;
        }
        n.unbonding = n.unbonding.saturating_add(amount);
        n.unbonding_release_epoch = epoch + unbonding_epochs;
        Ok(())
    }

    /// Takes released unbonded stake (the canister then transfers it out).
    pub fn take_unbonded(&mut self, p: &Principal, epoch: u64) -> Result<u128, MiningError> {
        let n = self.nodes.get_mut(p).ok_or(MiningError::NotRegistered)?;
        if n.unbonding == 0 {
            return Err(MiningError::InvalidInput("nothing unbonding".into()));
        }
        if epoch < n.unbonding_release_epoch {
            return Err(MiningError::NotReady(format!("unlocks at epoch {}", n.unbonding_release_epoch)));
        }
        let amt = n.unbonding;
        n.unbonding = 0;
        Ok(amt)
    }

    pub fn restore_unbonded(&mut self, p: &Principal, amount: u128) {
        if let Some(n) = self.nodes.get_mut(p) {
            n.unbonding = n.unbonding.saturating_add(amount);
        }
    }

    // ----- reports ------------------------------------------------------------------

    pub fn submit_report(&mut self, validator: Principal, epoch: u64, now_epoch: u64,
                         units: Vec<(Principal, u64)>, failed: Vec<Principal>) -> Result<(), MiningError> {
        match self.nodes.get(&validator) {
            Some(n) if n.active && n.role == Role::Validator => {}
            _ => return Err(MiningError::NotValidator),
        }
        if epoch >= now_epoch {
            return Err(MiningError::EpochNotOver);
        }
        if epoch < self.next_epoch_to_finalize {
            return Err(MiningError::AlreadyFinalized);
        }
        if units.len() > 10_000 || failed.len() > 10_000 {
            return Err(MiningError::InvalidInput("report too large".into()));
        }
        let cap = self.params.max_units_per_miner;
        let is_miner = |p: &Principal| self.nodes.get(p).map_or(false, |n| n.active && n.role == Role::Miner);
        let mut seen = BTreeSet::new();
        let units: Vec<(Principal, u64)> = units
            .into_iter()
            .filter(|(p, _)| is_miner(p) && seen.insert(*p))
            .map(|(p, u)| (p, u.min(cap)))
            .collect();
        let failed: Vec<Principal> = failed.into_iter().filter(|p| is_miner(p)).collect::<BTreeSet<_>>().into_iter().collect();
        self.reports.entry(epoch).or_default().insert(validator, Report { validator, units, failed });
        Ok(())
    }

    // ----- finalization ---------------------------------------------------------------

    fn accrue(&mut self, to: Account, amount: u128) {
        if amount > 0 {
            *self.accrued.entry(to).or_insert(0) += amount;
            self.committed += amount;
        }
    }

    /// Pays out the next unfinalized epoch. Deterministic: anyone may call it.
    pub fn finalize(&mut self, epoch: u64, now_epoch: u64) -> Result<EpochRecord, MiningError> {
        if epoch < self.next_epoch_to_finalize {
            return Err(MiningError::AlreadyFinalized);
        }
        if epoch != self.next_epoch_to_finalize {
            return Err(MiningError::OutOfOrder(self.next_epoch_to_finalize));
        }
        if epoch >= now_epoch {
            return Err(MiningError::EpochNotOver);
        }
        // Only reports from validators still active count.
        let reports: Vec<Report> = self
            .reports
            .remove(&epoch)
            .unwrap_or_default()
            .into_values()
            .filter(|r| self.nodes.get(&r.validator).map_or(false, |n| n.active && n.role == Role::Validator))
            .collect();
        let quorum_met = reports.len() as u32 >= self.params.report_quorum;
        if !quorum_met && now_epoch < epoch + 1 + self.params.grace_epochs {
            // Put reports back; wait for more validators until the grace period ends.
            let map = reports.into_iter().map(|r| (r.validator, r)).collect();
            self.reports.insert(epoch, map);
            return Err(MiningError::NotReady("waiting for validator quorum".into()));
        }

        let remaining = self.params.max_supply.saturating_sub(self.committed);
        let reward = self.scheduled_reward(epoch).min(remaining);
        let mut rec = EpochRecord {
            epoch,
            reward,
            dev_amount: 0,
            validator_amount: 0,
            miner_amount: 0,
            unminted: reward,
            reports: reports.len() as u32,
            miners_paid: 0,
            slashed: Vec::new(),
        };
        self.next_epoch_to_finalize = epoch + 1;
        if !quorum_met {
            self.epochs.insert(epoch, rec.clone());
            return Ok(rec);
        }

        // Slashing: miners independently flagged by >= slash_quorum validators.
        let mut flags: BTreeMap<Principal, u32> = BTreeMap::new();
        for r in &reports {
            for m in &r.failed {
                *flags.entry(*m).or_insert(0) += 1;
            }
        }
        let slashed: BTreeSet<Principal> = flags
            .into_iter()
            .filter(|(_, c)| *c >= self.params.slash_quorum)
            .map(|(p, _)| p)
            .collect();
        for p in &slashed {
            if let Some(n) = self.nodes.get_mut(p) {
                let cut = n.stake * self.params.slash_bps as u128 / BPS;
                n.stake -= cut;
                n.slashed_total += cut;
                if n.stake < self.params.min_miner_stake {
                    n.active = false; // must re-stake to mine again
                }
                self.pending_burn += cut;
                rec.slashed.push((*p, cut));
            }
        }

        // Miner work = median across validators (a validator that didn't list a
        // miner counts as 0), so one lying validator can't inflate anyone.
        let miners: BTreeSet<Principal> = reports.iter().flat_map(|r| r.units.iter().map(|(m, _)| *m)).collect();
        let work: Vec<(Principal, u64)> = miners
            .into_iter()
            .filter(|m| !slashed.contains(m))
            .map(|m| {
                let v = reports
                    .iter()
                    .map(|r| r.units.iter().find(|(p, _)| *p == m).map(|(_, u)| *u).unwrap_or(0))
                    .collect();
                (m, median(v))
            })
            .filter(|(_, u)| *u > 0)
            .collect();
        let total_units: u128 = work.iter().map(|(_, u)| *u as u128).sum();
        if total_units == 0 {
            // Validators were present but no verified work happened: nothing is
            // created, not even the dev share.
            self.epochs.insert(epoch, rec.clone());
            return Ok(rec);
        }

        let dev = reward * self.dev_bps(epoch) as u128 / BPS;
        let val_pool = reward * self.params.validator_bps as u128 / BPS;
        let miner_pool = reward - dev - val_pool;

        let dev_account = self.dev_account;
        self.accrue(dev_account, dev);
        rec.dev_amount = dev;

        let per_val = val_pool / reports.len() as u128;
        for r in &reports {
            self.accrue(Account::of(r.validator), per_val);
            if let Some(n) = self.nodes.get_mut(&r.validator) {
                n.lifetime_rewards += per_val;
            }
        }
        rec.validator_amount = per_val * reports.len() as u128;

        for (m, u) in &work {
            let amt = miner_pool * *u as u128 / total_units;
            self.accrue(Account::of(*m), amt);
            rec.miner_amount += amt;
            if let Some(n) = self.nodes.get_mut(m) {
                n.lifetime_units += *u;
                n.lifetime_rewards += amt;
            }
        }
        rec.miners_paid = work.len() as u32;
        rec.unminted = reward - rec.dev_amount - rec.validator_amount - rec.miner_amount;
        self.epochs.insert(epoch, rec.clone());
        Ok(rec)
    }

    // ----- claims ----------------------------------------------------------------------

    pub fn take_claim(&mut self, acct: &Account) -> u128 {
        let amt = self.accrued.remove(acct).unwrap_or(0);
        self.claimed += amt;
        amt
    }

    pub fn restore_claim(&mut self, acct: Account, amount: u128) {
        if amount > 0 {
            *self.accrued.entry(acct).or_insert(0) += amount;
            self.claimed -= amount;
        }
    }

    pub fn take_pending_burn(&mut self) -> u128 {
        std::mem::take(&mut self.pending_burn)
    }

    pub fn burn_done(&mut self, amount: u128) {
        self.burned += amount;
    }

    pub fn burn_failed(&mut self, amount: u128) {
        self.pending_burn += amount;
    }
}

#[cfg(test)]
mod tests;
