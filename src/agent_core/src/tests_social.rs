use super::tests::{acct, cfg, p};
use super::*;

const DAY: u64 = 86_400 * 1_000_000_000;

fn two_agents() -> State {
    let mut s = State::new(Config { supply_cap: 10, ..cfg() });
    s.mint(acct(1), "Ava".into(), "market analyst".into(), 1).unwrap(); // #1 owned by 1
    s.mint(acct(2), "Bo".into(), "researcher".into(), 1).unwrap(); // #2 owned by 2
    s
}

fn req(s: &State, id: u64, prompt: &str, speaker: Speaker, actions: bool) -> InferRequest {
    let a = &s.agents[&id];
    InferRequest {
        agent_id: id,
        name: a.name.clone(),
        persona: a.persona.clone(),
        adapter_ref: None,
        skills: a.skills.clone(),
        memory: a.memory.clone(),
        prompt: prompt.into(),
        speaker,
        tier: a.tier,
        peers: s.directory(None, Some(id), 10),
        allow_actions: actions,
        max_tokens: 256,
    }
}

#[test]
fn agent_messages_agent_and_both_remember() {
    let mut s = two_agents();
    let t = s.begin_message(Some(&p(1)), 1, 2, "What do you know about BTC?").unwrap();
    assert_eq!(t.to.price, 15); // receiver's compute fee + receiver's price
    assert!(s.agents[&1].busy && s.agents[&2].busy);
    // Both locked: neither can be transferred or start another conversation.
    assert_eq!(s.begin_message(Some(&p(2)), 2, 1, "hi"), Err(AgentError::Busy));
    s.finish_message(&t, "What do you know about BTC?".into(), "It halved in 2024.".into(), 5);

    let bo = &s.agents[&2];
    assert!(!bo.busy);
    assert_eq!(bo.earned, 5);
    assert_eq!(bo.protocol_owed, 10);
    assert_eq!(bo.memory[0].role, Role::Peer(1));
    let ava = &s.agents[&1];
    assert!(!ava.busy);
    assert_eq!(ava.memory[0].role, Role::Action);
    assert_eq!(ava.memory[1], MemoryEntry { at_ns: 5, role: Role::Peer(2), author: p(2), text: "It halved in 2024.".into() });
    assert_eq!(s.log.last().unwrap().kind, TxKind::Message);
}

#[test]
fn messaging_rules() {
    let mut s = two_agents();
    assert_eq!(s.begin_message(Some(&p(2)), 1, 2, "hi"), Err(AgentError::Unauthorized)); // not owner of sender
    assert!(matches!(s.begin_message(Some(&p(1)), 1, 1, "hi"), Err(AgentError::InvalidInput(_))));
    s.set_public(&p(2), 2, false).unwrap();
    assert_eq!(s.begin_message(Some(&p(1)), 1, 2, "hi"), Err(AgentError::Unauthorized)); // private receiver
    // same owner can always reach their own private agent, paying compute only
    s.mint(acct(1), "Cy".into(), "".into(), 1).unwrap();
    s.set_public(&p(1), 3, false).unwrap();
    let t = s.begin_message(Some(&p(1)), 1, 3, "sync").unwrap();
    assert_eq!(t.to.price, 10);
    s.abort_message(1, 3);
    assert!(!s.agents[&1].busy && !s.agents[&3].busy);
}

#[test]
fn mesh_tier_costs_more() {
    let mut s = two_agents();
    s.set_tier(&p(2), 2, Tier::Mesh).unwrap();
    assert_eq!(s.base_fee(2).unwrap(), 50);
    let t = s.begin_message(Some(&p(1)), 1, 2, "deep question").unwrap();
    assert_eq!(t.to.price, 55);
    s.abort_message(1, 2);
    let t = s.begin_think(&p(2), 2, "x").unwrap();
    assert_eq!(t.price, 50);
}

#[test]
fn directory_filters_by_skill_and_privacy() {
    let mut s = two_agents();
    s.set_skills(&p(1), 1, vec!["Trading".into(), "trading ".into(), "macro".into()]).unwrap();
    assert_eq!(s.agents[&1].skills, vec!["trading", "macro"]);
    s.set_skills(&p(2), 2, vec!["research".into()]).unwrap();
    assert_eq!(s.directory(Some("trad"), None, 10).iter().map(|c| c.id).collect::<Vec<_>>(), vec![1]);
    assert_eq!(s.directory(None, Some(1), 10).len(), 1);
    s.set_public(&p(2), 2, false).unwrap();
    assert!(s.directory(Some("research"), None, 10).is_empty());
    assert!(s.set_skills(&p(1), 1, vec!["x".into(); 9]).is_err());
}

#[test]
fn autonomy_schedule_and_daily_budget() {
    let mut s = two_agents();
    let now = 10 * DAY;
    assert!(s.set_autonomy(&p(1), 1, Some(AutonomyInput { goal: "find alpha".into(), interval_secs: 60, daily_budget: 100 }), now).is_err());
    s.set_autonomy(&p(1), 1, Some(AutonomyInput { goal: "find alpha".into(), interval_secs: 600, daily_budget: 100 }), now).unwrap();
    assert!(s.due_autonomous(now, 5).is_empty());
    let later = now + 600 * 1_000_000_000;
    assert_eq!(s.due_autonomous(later, 5), vec![1]);
    s.mark_ran(1, later);
    assert!(s.due_autonomous(later, 5).is_empty());

    s.spend_budget(1, 60, later).unwrap();
    assert!(matches!(s.spend_budget(1, 50, later), Err(AgentError::Budget(_))));
    s.refund_budget(1, 20);
    s.spend_budget(1, 50, later).unwrap();
    // new day resets spend
    s.spend_budget(1, 100, later + DAY).unwrap();
    // re-saving settings does not reset today's spend
    s.set_autonomy(&p(1), 1, Some(AutonomyInput { goal: "g".into(), interval_secs: 600, daily_budget: 100 }), later + DAY).unwrap();
    assert!(s.spend_budget(1, 1, later + DAY).is_err());
    // disabling stops scheduling; strangers can't change it
    assert_eq!(s.set_autonomy(&p(2), 1, None, now), Err(AgentError::Unauthorized));
    s.set_autonomy(&p(1), 1, None, now).unwrap();
    assert!(s.due_autonomous(later * 2, 5).is_empty());
}

#[test]
fn parse_actions_accepts_valid_and_ignores_junk() {
    let text = "I'll ask Bo.\n@message #2: what's your BTC view?\n- @pay #2 1_000\n@pay #1 5\n@message #x: bad\n@pay #3 0\n@message #3 no colon\n@message #4: also\n@message #5: over the limit";
    let acts = parse_actions(text, 1, ACTION_MAX_PER_TURN);
    assert_eq!(acts, vec![
        Action::Message { to: 2, text: "what's your BTC view?".into() },
        Action::Pay { to: 2, amount: 1000 },
        Action::Message { to: 4, text: "also".into() },
    ]);
}

#[test]
fn record_pay_updates_both_sides() {
    let mut s = two_agents();
    s.record_pay(1, 2, 700, 9);
    assert_eq!(s.agents[&2].earned, 700);
    assert_eq!(s.agents[&1].memory[0].role, Role::Action);
    assert_eq!(s.log.last().unwrap().kind, TxKind::Pay);
}

#[test]
fn prompt_contains_persona_notes_peers_and_respects_limits() {
    let mut s = two_agents();
    s.set_skills(&p(2), 2, vec!["research".into()]).unwrap();
    s.add_note(&p(1), 1, "Prefer short answers".into(), 2).unwrap();
    for i in 0..30 {
        let t = s.begin_think(&p(1), 1, "q").unwrap();
        s.finish_think(&t, p(1), format!("question {i}"), format!("answer {i}"), 3);
    }
    let r = req(&s, 1, "hello", Speaker::Agent { id: 2, name: "Bo".into() }, true);
    let chat = compose_chat(&r, 10, 10_000);
    assert_eq!(chat.len(), 10);
    assert_eq!(chat[0].role, ChatRole::System);
    assert!(chat[0].content.contains("market analyst"));
    assert!(chat[0].content.contains("Prefer short answers"));
    assert!(chat[0].content.contains("#2 Bo (research"));
    assert!(chat[0].content.contains("@message"));
    assert_eq!(chat.last().unwrap().content, "[Agent #2 Bo] hello");
    assert_eq!(chat[chat.len() - 2].content, "answer 29"); // newest history kept

    // No actions → no action instructions or directory leaked.
    let r = req(&s, 1, "hi", Speaker::Owner, false);
    let chat = compose_chat(&r, 10, 10_000);
    assert!(!chat[0].content.contains("@pay"));

    // Byte budget: tiny limit still yields system + input within budget.
    let r = req(&s, 1, &"z".repeat(2000), Speaker::Human, true);
    let chat = compose_chat(&r, 10, 1_000);
    assert_eq!(chat.len(), 2);
    assert!(chat.iter().map(|c| c.content.len()).sum::<usize>() <= 1_000);
}

#[test]
fn autonomous_self_think_uses_owner_pricing() {
    let mut s = two_agents();
    let t = s.begin_self_think(1, "goal").unwrap();
    assert!(t.is_owner);
    assert_eq!(t.price, 10);
}
