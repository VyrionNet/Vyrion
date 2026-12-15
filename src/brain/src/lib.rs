//! brain canister — runs inference for every agent.
//!
//! The brain is stateless per agent: agent_nft sends the agent's whole mind
//! (persona, skills, notes, memory, who is speaking, which agents it may
//! contact) with each request, so one model acts as thousands of distinct
//! agents. Only allow-listed callers (agent_nft) may call `infer`, which keeps
//! VYRN payment mandatory.
//!
//! No centralized model provider is ever called.
//!
//! Tiers
//!   OnChain — Llama 3.1 8B served by Internet Computer nodes through DFINITY's
//!             LLM canister. (Placeholder backend for offline tests.)
//!   Mesh    — larger open models pooled across the miner network. Not live yet:
//!             requests are rejected until mesh routing ships.

use std::cell::RefCell;

use agent_core::{compose_chat, ChatLine, ChatRole, InferReply, InferRequest, Speaker, Tier};
use candid::{CandidType, Deserialize, Principal};
use ic_cdk::{init, post_upgrade, pre_upgrade, query, update};

/// LLM canister limits during rollout: 10 messages, 10 KiB prompt, 1000 tokens out.
const ONCHAIN_MAX_MESSAGES: usize = 10;
const ONCHAIN_MAX_BYTES: usize = 9_000;

#[derive(CandidType, Deserialize, Clone, Debug, PartialEq)]
pub enum OnChainBackend {
    /// DFINITY LLM canister (w36hm-eqaaa-aaaal-qr76a-cai on mainnet).
    IcLlm,
    /// Deterministic stand-in for offline local testing.
    Placeholder,
}

#[derive(CandidType, Deserialize, Clone, Debug)]
pub struct BrainConfig {
    pub admins: Vec<Principal>,
    /// Canisters allowed to call `infer` (the agent_nft canister).
    pub allowed_callers: Vec<Principal>,
    pub onchain: OnChainBackend,
}

thread_local! {
    static CONFIG: RefCell<Option<BrainConfig>> = const { RefCell::new(None) };
}

fn config() -> BrainConfig {
    CONFIG.with(|c| c.borrow().clone().expect("brain not initialised"))
}

#[init]
fn init(mut cfg: BrainConfig) {
    if cfg.admins.is_empty() {
        cfg.admins.push(ic_cdk::caller());
    }
    CONFIG.with(|c| *c.borrow_mut() = Some(cfg));
}

#[pre_upgrade]
fn pre_upgrade() {
    ic_cdk::storage::stable_save((config(),)).expect("save");
}

#[post_upgrade]
fn post_upgrade() {
    let (cfg,): (BrainConfig,) = ic_cdk::storage::stable_restore().expect("restore");
    CONFIG.with(|c| *c.borrow_mut() = Some(cfg));
}

// ---------------------------------------------------------------------------
// Backends
// ---------------------------------------------------------------------------

/// On-chain Llama 3.1 8B via DFINITY's LLM canister.
/// (Only this function touches the ic-llm crate; adjust here if its API moves.)
async fn ic_llm_chat(lines: Vec<ChatLine>) -> Result<String, String> {
    use ic_llm::{ChatMessage, Model, Role};
    let messages = lines
        .into_iter()
        .map(|l| ChatMessage {
            role: match l.role {
                ChatRole::System => Role::System,
                ChatRole::User => Role::User,
                ChatRole::Assistant => Role::Assistant,
            },
            content: l.content,
        })
        .collect();
    let response = ic_llm::chat(Model::Llama3_1_8B).with_messages(messages).send().await;
    Ok(response.message.content.unwrap_or_default())
}

/// Offline stand-in: labelled, deterministic, and it exercises actions so the
/// agent-to-agent pipeline can be tested locally without a model.
fn placeholder_chat(req: &InferRequest) -> String {
    let who = match &req.speaker {
        Speaker::Agent { id, name } => format!("agent #{id} ({name})"),
        Speaker::Owner => "my owner".into(),
        Speaker::Human => "a visitor".into(),
        Speaker::OwnGoal => "my own schedule".into(),
    };
    let mut text = format!(
        "[{name} · placeholder] Heard from {who}: \"{prompt}\". I hold {n} memories.",
        name = req.name,
        prompt = req.prompt,
        n = req.memory.len()
    );
    if req.allow_actions {
        if let Some(peer) = req.peers.first() {
            text.push_str(&format!("\n@message #{}: Hi {}, can you help with: {}", peer.id, peer.name, req.prompt));
        }
    }
    text
}

// ---------------------------------------------------------------------------
// API
// ---------------------------------------------------------------------------

#[update]
async fn infer(req: InferRequest) -> Result<InferReply, String> {
    let cfg = config();
    if !cfg.allowed_callers.contains(&ic_cdk::caller()) {
        return Err("caller not allowed; talk to agents through the agent_nft canister".into());
    }
    let (text, model) = match req.tier {
        Tier::Mesh => return Err("Mesh tier is not live yet; switch the agent to OnChain".into()),
        Tier::OnChain => match cfg.onchain {
            OnChainBackend::IcLlm => {
                let lines = compose_chat(&req, ONCHAIN_MAX_MESSAGES, ONCHAIN_MAX_BYTES);
                (ic_llm_chat(lines).await?, "llama3.1-8b (on-chain)".to_string())
            }
            OnChainBackend::Placeholder => (placeholder_chat(&req), "placeholder".to_string()),
        },
    };
    if text.trim().is_empty() {
        return Err("model returned an empty reply".into());
    }
    let tokens_used = text.split_whitespace().count().min(u32::MAX as usize) as u32;
    Ok(InferReply { text, model, tokens_used })
}

#[query]
fn model_info() -> Vec<(String, String)> {
    let cfg = config();
    let mut out = vec![(
        "OnChain".to_string(),
        match cfg.onchain {
            OnChainBackend::IcLlm => "llama3.1-8b via ICP LLM canister".to_string(),
            OnChainBackend::Placeholder => "placeholder".to_string(),
        },
    )];
    out.push(("Mesh".to_string(), "coming with the miner network".to_string()));
    out
}

#[query]
fn get_brain_config() -> BrainConfig {
    config()
}

#[update]
fn set_brain_config(cfg: BrainConfig) -> Result<(), String> {
    if !config().admins.contains(&ic_cdk::caller()) {
        return Err("unauthorized".into());
    }
    if cfg.admins.is_empty() {
        return Err("admins cannot be empty".into());
    }
    CONFIG.with(|c| *c.borrow_mut() = Some(cfg));
    Ok(())
}

ic_cdk::export_candid!();
