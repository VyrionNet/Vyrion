use super::*;

pub(crate) fn p(n: u8) -> Principal {
    #[cfg(not(feature = "candid"))]
    {
        Principal([n; 8])
    }
    #[cfg(feature = "candid")]
    {
        Principal::from_slice(&[n; 8])
    }
}

pub(crate) fn acct(n: u8) -> Account {
    Account::of(p(n))
}

pub(crate) fn cfg() -> Config {
    Config {
        name: "Agents".into(),
        symbol: "AGT".into(),
        description: "test".into(),
        supply_cap: 3,
        mint_price: 100,
        mint_enabled: true,
        compute_fee: 10,
        mesh_fee: 40,
        max_turns: 6,
        min_autonomy_interval_secs: 300,
        default_price_per_think: 5,
        vyrn_ledger: None,
        brain: None,
        treasury: acct(99),
        ecdsa_key_name: "dfx_test_key".into(),
        admins: vec![p(99)],
    }
}

fn state_with_agent() -> (State, u64) {
    let mut s = State::new(cfg());
    let id = s.mint(acct(1), "Ava".into(), "curious analyst".into(), 1).unwrap();
    (s, id)
}

#[test]
fn mint_assigns_sequential_ids_and_respects_cap() {
    let mut s = State::new(cfg());
    assert_eq!(s.mint(acct(1), "a".into(), "".into(), 1).unwrap(), 1);
    assert_eq!(s.mint(acct(2), "b".into(), "".into(), 1).unwrap(), 2);
    assert_eq!(s.mint(acct(1), "c".into(), "".into(), 1).unwrap(), 3);
    assert_eq!(s.mint(acct(1), "d".into(), "".into(), 1), Err(AgentError::SupplyCapReached));
    assert_eq!(s.balance_of(&acct(1)), 2);
    assert_eq!(s.total_supply(), 3);
    assert_eq!(s.log.len(), 3);
}

#[test]
fn mint_validates_input() {
    let mut s = State::new(cfg());
    assert!(matches!(s.mint(acct(1), "   ".into(), "".into(), 1), Err(AgentError::InvalidInput(_))));
    let long = "x".repeat(NAME_MAX + 1);
    assert!(matches!(s.mint(acct(1), long, "".into(), 1), Err(AgentError::InvalidInput(_))));
}

#[test]
fn zero_subaccount_is_same_as_none() {
    let mut s = State::new(cfg());
    let with_zero = Account { owner: p(1), subaccount: Some([0; 32]) };
    s.mint(with_zero, "a".into(), "".into(), 1).unwrap();
    assert_eq!(s.balance_of(&acct(1)), 1);
    assert_eq!(s.owner_of(1).unwrap(), acct(1));
}

#[test]
fn transfer_requires_owner_and_moves_token() {
    let (mut s, id) = state_with_agent();
    assert_eq!(s.transfer(&acct(2), id, acct(3), 2, None), Err(TransferError::Unauthorized));
    assert_eq!(s.transfer(&acct(1), id, acct(1), 2, None), Err(TransferError::InvalidRecipient));
    assert_eq!(s.transfer(&acct(1), 42, acct(2), 2, None), Err(TransferError::NonExistingTokenId));
    s.transfer(&acct(1), id, acct(2), 2, None).unwrap();
    assert_eq!(s.owner_of(id), Some(acct(2)));
    assert_eq!(s.tokens_of(&acct(2), None, None), vec![id]);
    assert!(s.tokens_of(&acct(1), None, None).is_empty());
}

#[test]
fn memory_travels_with_the_token() {
    let (mut s, id) = state_with_agent();
    s.add_note(&p(1), id, "likes chess".into(), 2).unwrap();
    s.transfer(&acct(1), id, acct(2), 3, None).unwrap();
    assert_eq!(s.memory(&p(1), id), Err(AgentError::Unauthorized));
    assert_eq!(s.memory(&p(2), id).unwrap()[0].text, "likes chess");
}

#[test]
fn approvals_work_and_are_cleared_on_transfer() {
    let (mut s, id) = state_with_agent();
    assert_eq!(s.approve(&acct(2), id, acct(5), None, 2), Err(AgentError::Unauthorized));
    s.approve(&acct(1), id, acct(5), None, 2).unwrap();
    assert!(s.is_approved(id, &acct(5), 3));
    // wrong `from` is rejected
    assert_eq!(s.transfer_from(&acct(5), &acct(2), id, acct(6), 3, None), Err(TransferError::Unauthorized));
    s.transfer_from(&acct(5), &acct(1), id, acct(6), 3, None).unwrap();
    assert_eq!(s.owner_of(id), Some(acct(6)));
    assert!(!s.is_approved(id, &acct(5), 4));
    assert_eq!(s.transfer_from(&acct(5), &acct(6), id, acct(5), 4, None), Err(TransferError::Unauthorized));
}

#[test]
fn approvals_expire_and_can_be_revoked() {
    let (mut s, id) = state_with_agent();
    s.approve(&acct(1), id, acct(5), Some(10), 2).unwrap();
    assert!(s.is_approved(id, &acct(5), 9));
    assert!(!s.is_approved(id, &acct(5), 10));
    s.approve(&acct(1), id, acct(7), None, 2).unwrap();
    s.revoke(&acct(1), id, Some(acct(7)), 3).unwrap();
    assert!(!s.is_approved(id, &acct(7), 3));
}

#[test]
fn think_pricing_owner_vs_public() {
    let (mut s, id) = state_with_agent();
    let t = s.begin_think(&p(1), id, "hi").unwrap();
    assert!(t.is_owner);
    assert_eq!(t.price, 10); // owner pays compute fee only
    s.finish_think(&t, p(1), "hi".into(), "hello".into(), 5);

    let t = s.begin_think(&p(2), id, "yo").unwrap();
    assert!(!t.is_owner);
    assert_eq!(t.price, 15); // compute fee + agent price
    s.finish_think(&t, p(2), "yo".into(), "sup".into(), 6);

    let a = &s.agents[&id];
    assert_eq!(a.interactions, 2);
    assert_eq!(a.earned, 5);
    assert_eq!(a.protocol_owed, 20);
    assert_eq!(a.memory.len(), 4);
    assert_eq!(s.withdrawable(id, 25).unwrap(), 5);
    assert_eq!(s.withdrawable(id, 3).unwrap(), 0);
}

#[test]
fn private_agent_rejects_strangers() {
    let (mut s, id) = state_with_agent();
    s.set_public(&p(1), id, false).unwrap();
    assert_eq!(s.begin_think(&p(2), id, "hi"), Err(AgentError::Unauthorized));
    assert!(s.begin_think(&p(1), id, "hi").is_ok());
}

#[test]
fn busy_agent_blocks_second_think_and_transfer() {
    let (mut s, id) = state_with_agent();
    let t = s.begin_think(&p(1), id, "hi").unwrap();
    assert_eq!(s.begin_think(&p(2), id, "hi"), Err(AgentError::Busy));
    assert!(matches!(s.transfer(&acct(1), id, acct(2), 2, None), Err(TransferError::GenericError { .. })));
    assert_eq!(s.wipe_memory(&p(1), id), Err(AgentError::Busy));
    s.abort_think(id);
    assert!(s.transfer(&acct(1), id, acct(2), 2, None).is_ok());
    let _ = t;
}

#[test]
fn memory_is_bounded_and_utf8_safe() {
    let (mut s, id) = state_with_agent();
    for i in 0..(MEMORY_CAP as u64) {
        let t = s.begin_think(&p(1), id, "q").unwrap();
        s.finish_think(&t, p(1), "q".into(), format!("a{i}"), i);
    }
    let mem = &s.agents[&id].memory;
    assert_eq!(mem.len(), MEMORY_CAP);
    assert_eq!(mem.last().unwrap().text, format!("a{}", MEMORY_CAP - 1));

    let t = s.begin_think(&p(1), id, "q").unwrap();
    s.finish_think(&t, p(1), "q".into(), "é".repeat(MEMORY_ENTRY_MAX), 1);
    let last = &s.agents[&id].memory.last().unwrap().text;
    assert!(last.len() <= MEMORY_ENTRY_MAX);
}

#[test]
fn agent_wallet_subaccounts_are_unique_and_decodable() {
    let a = agent_subaccount(1);
    let b = agent_subaccount(2);
    assert_ne!(a, b);
    assert_eq!(a[0], AGENT_SUBACCOUNT_TAG);
    assert_eq!(u64::from_be_bytes(b[24..].try_into().unwrap()), 2);
    assert_ne!(agent_key_derivation_path(1), agent_key_derivation_path(2));
}

#[test]
fn pagination() {
    let mut s = State::new(Config { supply_cap: 1000, ..cfg() });
    for _ in 0..250 {
        s.mint(acct(1), "a".into(), "".into(), 1).unwrap();
    }
    assert_eq!(s.tokens(None, None).len(), DEFAULT_TAKE as usize);
    assert_eq!(s.tokens(Some(240), None), (241..=250).collect::<Vec<_>>());
    assert_eq!(s.tokens(None, Some(10_000)).len(), 250);
    assert_eq!(s.transactions(248, 10).len(), 2);
}

#[test]
fn only_owner_can_edit() {
    let (mut s, id) = state_with_agent();
    assert_eq!(s.set_persona(&p(2), id, "evil".into()), Err(AgentError::Unauthorized));
    assert_eq!(s.set_price(&p(2), id, 0), Err(AgentError::Unauthorized));
    s.set_persona(&p(1), id, "kind tutor".into()).unwrap();
    s.set_adapter(&p(1), id, Some("lora:abc".into())).unwrap();
    let prof = s.profile(id, p(50)).unwrap();
    assert_eq!(prof.persona, "kind tutor");
    assert_eq!(prof.wallet.subaccount, Some(agent_subaccount(id)));
}
