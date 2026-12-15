use super::*;

fn p(n: u8) -> Principal {
    #[cfg(not(feature = "candid"))]
    {
        Principal([n; 8])
    }
    #[cfg(feature = "candid")]
    {
        Principal::from_slice(&[n; 8])
    }
}

const E8: u128 = 100_000_000;

fn small_params() -> Params {
    Params {
        max_supply: 1_000_000,
        initial_epoch_reward: 1_000,
        halving_interval_epochs: 100,
        epoch_secs: 10,
        genesis_ns: 0,
        dev_bps_by_era: vec![500, 250],
        validator_bps: 1_000,
        min_miner_stake: 100,
        min_validator_stake: 500,
        unbonding_epochs: 5,
        report_quorum: 2,
        slash_bps: 2_000,
        slash_quorum: 2,
        max_units_per_miner: 1_000_000,
        grace_epochs: 3,
    }
}

const DEV: u8 = 200;

/// Validators 10, 11, 12; miners 1, 2, 3.
fn network() -> State {
    let mut s = State::new(small_params(), Account::of(p(DEV))).unwrap();
    for v in [10, 11, 12] {
        s.register(p(v), Role::Validator, 500, format!("val{v}"), 0).unwrap();
    }
    for m in [1, 2, 3] {
        s.register(p(m), Role::Miner, 100, format!("miner{m}"), 0).unwrap();
    }
    s
}

#[test]
fn default_schedule_never_exceeds_cap_and_ends_dev_share() {
    let params = default_params(0);
    params.validate().unwrap();
    let s = State::new(params.clone(), Account::of(p(DEV))).unwrap();
    let mut total: u128 = 0;
    for era in 0..128u64 {
        total += s.scheduled_reward(era * params.halving_interval_epochs) * params.halving_interval_epochs as u128;
    }
    assert!(total <= params.max_supply);
    assert!(total > params.max_supply * 9_999 / 10_000, "should emit ~all of the cap");
    assert_eq!(s.scheduled_reward(0), params.initial_epoch_reward);
    assert_eq!(s.scheduled_reward(params.halving_interval_epochs), params.initial_epoch_reward / 2);
    // ~299.45 VYRN per hour in era 0
    assert_eq!(params.initial_epoch_reward / E8, 299);
    assert_eq!(s.dev_bps(0), 500);
    assert_eq!(s.dev_bps(params.halving_interval_epochs), 250);
    assert_eq!(s.dev_bps(2 * params.halving_interval_epochs), 0);
    assert_eq!(s.dev_bps(50 * params.halving_interval_epochs), 0);
}

#[test]
fn ledger_starts_empty_no_premine() {
    let s = network();
    assert_eq!(s.committed, 0);
    assert!(s.accrued.is_empty());
}

#[test]
fn dev_share_can_only_go_down() {
    let mut s = network();
    assert!(s.lower_dev_schedule(vec![600]).is_err());
    assert!(s.lower_dev_schedule(vec![500, 250, 100]).is_err()); // can't extend
    s.lower_dev_schedule(vec![300, 0]).unwrap();
    assert_eq!(s.params.dev_bps_by_era, vec![300, 0]);
    assert!(s.lower_dev_schedule(vec![400]).is_err());
    s.lower_dev_schedule(vec![]).unwrap();
    assert_eq!(s.dev_bps(0), 0);
}

#[test]
fn rejects_greedy_parameters() {
    let mut bad = small_params();
    bad.dev_bps_by_era = vec![4_500];
    assert!(State::new(bad, Account::of(p(DEV))).is_err());
    let mut bad = small_params();
    bad.initial_epoch_reward = 10_000; // 10_000 * 200 > 1_000_000
    assert!(State::new(bad, Account::of(p(DEV))).is_err());
}

#[test]
fn epoch_pays_miners_by_median_work_validators_and_dev() {
    let mut s = network();
    s.submit_report(p(10), 0, 1, vec![(p(1), 300), (p(2), 100)], vec![]).unwrap();
    s.submit_report(p(11), 0, 1, vec![(p(1), 300), (p(2), 100)], vec![]).unwrap();
    // A lying validator inflates miner 3 and itself can't push it through.
    s.submit_report(p(12), 0, 1, vec![(p(1), 300), (p(2), 100), (p(3), 1_000_000)], vec![]).unwrap();
    let r = s.finalize(0, 1).unwrap();
    assert_eq!(r.reward, 1_000);
    assert_eq!(r.dev_amount, 50);
    assert_eq!(r.validator_amount, 99); // 100 / 3 each, remainder unminted
    let pool = 1_000 - 50 - 100;
    assert_eq!(s.accrued[&Account::of(p(1))], pool * 300 / 400);
    assert_eq!(s.accrued[&Account::of(p(2))], pool * 100 / 400);
    assert!(!s.accrued.contains_key(&Account::of(p(3)))); // median of (0,0,1M) = 0
    assert_eq!(r.miners_paid, 2);
    assert_eq!(r.dev_amount + r.validator_amount + r.miner_amount + r.unminted, r.reward);
    assert_eq!(s.committed, r.reward - r.unminted);
}

#[test]
fn no_quorum_waits_then_closes_unpaid() {
    let mut s = network();
    s.submit_report(p(10), 0, 1, vec![(p(1), 10)], vec![]).unwrap();
    assert!(matches!(s.finalize(0, 1), Err(MiningError::NotReady(_))));
    // report survives the failed attempt
    s.submit_report(p(11), 0, 2, vec![(p(1), 10)], vec![]).unwrap();
    assert!(s.finalize(0, 2).is_ok());

    // Epoch 1: only one validator, grace passes → closed with nothing minted (incl. dev).
    s.submit_report(p(10), 1, 2, vec![(p(1), 10)], vec![]).unwrap();
    assert!(s.finalize(1, 3).is_err());
    let r = s.finalize(1, 5).unwrap();
    assert_eq!(r.unminted, r.reward);
    assert_eq!(r.dev_amount, 0);
}

#[test]
fn no_work_means_nothing_minted_even_for_dev() {
    let mut s = network();
    s.submit_report(p(10), 0, 1, vec![], vec![]).unwrap();
    s.submit_report(p(11), 0, 1, vec![], vec![]).unwrap();
    let r = s.finalize(0, 1).unwrap();
    assert_eq!(r.dev_amount, 0);
    assert_eq!(r.unminted, r.reward);
    assert_eq!(s.committed, 0);
}

#[test]
fn finalize_in_order_only() {
    let mut s = network();
    assert_eq!(s.finalize(1, 5), Err(MiningError::OutOfOrder(0)));
    assert_eq!(s.finalize(0, 0), Err(MiningError::EpochNotOver));
}

#[test]
fn reports_validated() {
    let mut s = network();
    assert_eq!(s.submit_report(p(1), 0, 1, vec![], vec![]), Err(MiningError::NotValidator));
    assert_eq!(s.submit_report(p(10), 1, 1, vec![], vec![]), Err(MiningError::EpochNotOver));
    // unknown miners and duplicates are dropped, units capped
    s.params.max_units_per_miner = 50;
    s.submit_report(p(10), 0, 1, vec![(p(99), 5), (p(1), 500), (p(1), 7)], vec![]).unwrap();
    assert_eq!(s.reports[&0][&p(10)].units, vec![(p(1), 50)]);
}

#[test]
fn slashing_needs_quorum_burns_stake_and_forfeits_reward() {
    let mut s = network();
    s.register(p(4), Role::Miner, 1_000, "m4".into(), 0).unwrap();
    // one validator flags miner 4: not enough
    s.submit_report(p(10), 0, 1, vec![(p(4), 100), (p(1), 100)], vec![p(4)]).unwrap();
    s.submit_report(p(11), 0, 1, vec![(p(4), 100), (p(1), 100)], vec![]).unwrap();
    let r = s.finalize(0, 1).unwrap();
    assert!(r.slashed.is_empty());
    // two validators flag it
    s.submit_report(p(10), 1, 2, vec![(p(4), 100), (p(1), 100)], vec![p(4)]).unwrap();
    s.submit_report(p(11), 1, 2, vec![(p(4), 100), (p(1), 100)], vec![p(4)]).unwrap();
    let r = s.finalize(1, 2).unwrap();
    assert_eq!(r.slashed, vec![(p(4), 200)]);
    assert_eq!(s.nodes[&p(4)].stake, 800);
    assert_eq!(s.pending_burn, 200);
    assert_eq!(r.miners_paid, 1); // slashed miner gets nothing this epoch
    let burn = s.take_pending_burn();
    s.burn_done(burn);
    assert_eq!(s.burned, 200);
}

#[test]
fn slashing_below_minimum_deactivates() {
    let mut s = network();
    s.submit_report(p(10), 0, 1, vec![(p(1), 1)], vec![p(1)]).unwrap();
    s.submit_report(p(11), 0, 1, vec![(p(1), 1)], vec![p(1)]).unwrap();
    s.finalize(0, 1).unwrap();
    assert!(!s.nodes[&p(1)].active);
    assert!(s.submit_report(p(10), 1, 2, vec![(p(1), 1)], vec![]).is_ok());
    assert!(s.reports[&1][&p(10)].units.is_empty()); // inactive miner ignored
}

#[test]
fn registration_and_unbonding() {
    let mut s = network();
    assert_eq!(s.register(p(1), Role::Miner, 100, "x".into(), 0), Err(MiningError::AlreadyRegistered));
    assert_eq!(s.register(p(7), Role::Validator, 100, "x".into(), 0), Err(MiningError::StakeTooLow(500)));
    s.add_stake(&p(1), 50).unwrap();
    assert!(s.unbond(&p(1), 100, 3).is_err()); // would leave 50 < min
    s.unbond(&p(1), 150, 3).unwrap();
    assert!(!s.nodes[&p(1)].active);
    assert!(matches!(s.take_unbonded(&p(1), 7), Err(MiningError::NotReady(_))));
    assert_eq!(s.take_unbonded(&p(1), 8).unwrap(), 150);
    assert!(s.take_unbonded(&p(1), 9).is_err());
    s.restore_unbonded(&p(1), 150);
    assert_eq!(s.take_unbonded(&p(1), 9).unwrap(), 150);
}

#[test]
fn claims_and_supply_cap() {
    let mut params = small_params();
    params.max_supply = 1_500; // cap below two full epochs
    params.initial_epoch_reward = 1_000;
    params.halving_interval_epochs = 1; // 1000*2*1 > 1500 would fail validate…
    assert!(State::new(params.clone(), Account::of(p(DEV))).is_err());
    params.max_supply = 2_000;
    let mut s = State::new(params, Account::of(p(DEV))).unwrap();
    for v in [10, 11] {
        s.register(p(v), Role::Validator, 500, String::new(), 0).unwrap();
    }
    s.register(p(1), Role::Miner, 100, String::new(), 0).unwrap();
    for e in 0..20 {
        s.submit_report(p(10), e, e + 1, vec![(p(1), 5)], vec![]).unwrap();
        s.submit_report(p(11), e, e + 1, vec![(p(1), 5)], vec![]).unwrap();
        s.finalize(e, e + 1).unwrap();
    }
    assert!(s.committed <= 2_000);
    let me = Account::of(p(1));
    let amt = s.take_claim(&me);
    assert!(amt > 0);
    assert_eq!(s.take_claim(&me), 0);
    s.restore_claim(me, amt);
    assert_eq!(s.take_claim(&me), amt);
    assert_eq!(s.claimed, amt);
    assert!(s.take_claim(&Account::of(p(DEV))) > 0);
}

#[test]
fn halving_applies_to_payouts() {
    let mut s = network();
    s.params.halving_interval_epochs = 1;
    s.params.initial_epoch_reward = 1_000;
    for e in 0..3 {
        s.submit_report(p(10), e, e + 1, vec![(p(1), 1)], vec![]).unwrap();
        s.submit_report(p(11), e, e + 1, vec![(p(1), 1)], vec![]).unwrap();
        let r = s.finalize(e, e + 1).unwrap();
        assert_eq!(r.reward, 1_000 >> e);
    }
    assert_eq!(s.epochs[&2].dev_amount, 0); // era 2: dev share ended
}

#[test]
fn zero_stake_launch_allows_registration_and_rewards() {
    let mut params = small_params();
    params.min_miner_stake = 0;
    params.min_validator_stake = 0;
    let mut s = State::new(params, Account::of(p(DEV))).unwrap();
    for v in [10, 11] {
        s.register(p(v), Role::Validator, 0, String::new(), 0).unwrap();
    }
    s.register(p(1), Role::Miner, 0, String::new(), 0).unwrap();
    s.submit_report(p(10), 0, 1, vec![(p(1), 10)], vec![]).unwrap();
    s.submit_report(p(11), 0, 1, vec![(p(1), 10)], vec![]).unwrap();
    let r = s.finalize(0, 1).unwrap();
    assert!(r.miner_amount > 0 && r.dev_amount > 0);
    // with zero stake, a caught cheater has nothing to slash; it only forfeits the epoch reward
    s.submit_report(p(10), 1, 2, vec![(p(1), 10)], vec![p(1)]).unwrap();
    s.submit_report(p(11), 1, 2, vec![(p(1), 10)], vec![p(1)]).unwrap();
    let r = s.finalize(1, 2).unwrap();
    assert_eq!(r.miners_paid, 0);
    assert_eq!(s.nodes[&p(1)].stake, 0);
}
