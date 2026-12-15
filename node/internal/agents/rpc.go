package agents

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/vyrion-network/vyrion-node/internal/aiengine"
	"github.com/vyrion-network/vyrion-node/internal/blockchain"
	"github.com/vyrion-network/vyrion-node/internal/inference"
	"github.com/vyrion-network/vyrion-node/internal/rpc"
)

// optAmount reads an optional VYRN amount (missing, "", 0 → 0).
func optAmount(p []json.RawMessage, i int) (uint64, error) {
	if i >= len(p) {
		return 0, nil
	}
	var str string
	if json.Unmarshal(p[i], &str) != nil {
		str = strings.TrimSpace(string(p[i]))
	}
	if str == "" || str == "0" || str == "null" {
		return 0, nil
	}
	v, err := parseAmount(str)
	if err != nil {
		return 0, rpc.ParamError{Msg: err.Error()}
	}
	return v, nil
}

func amountArg(p []json.RawMessage, i int) (uint64, error) {
	if i >= len(p) {
		return 0, rpc.ParamError{Msg: fmt.Sprintf("missing amount (param %d)", i+1)}
	}
	var s string
	if json.Unmarshal(p[i], &s) != nil {
		s = strings.TrimSpace(string(p[i]))
	}
	if strings.TrimSpace(s) == "0" {
		return 0, nil
	}
	v, err := parseAmount(s)
	if err != nil {
		return 0, rpc.ParamError{Msg: "amount: " + err.Error()}
	}
	return v, nil
}

func strArg(p []json.RawMessage, i int) string {
	if i >= len(p) {
		return ""
	}
	var s string
	if json.Unmarshal(p[i], &s) != nil {
		s = strings.Trim(strings.TrimSpace(string(p[i])), `"`)
	}
	return strings.TrimSpace(s)
}

func boolArg(p []json.RawMessage, i int, def bool) bool {
	if i >= len(p) {
		return def
	}
	switch strings.ToLower(strings.Trim(strings.TrimSpace(string(p[i])), `"`)) {
	case "true", "1", "yes", "on":
		return true
	case "false", "0", "no", "off":
		return false
	}
	return def
}

// Methods returns the AI-engine and agent RPC methods.
func (m *Manager) Methods(engine *aiengine.Engine, sendTo func(to string, amount uint64, memo string) (any, error)) map[string]rpc.Method {
	out := map[string]rpc.Method{}
	add := func(name, help string, fn func(p []json.RawMessage) (any, error)) {
		out[name] = rpc.Method{Help: help, Fn: fn}
	}

	m.spaceMethods(add)

	// ---- AI engine ----
	add("getaiengine", "Local AI engine status (what is running, install progress, models).", func(p []json.RawMessage) (any, error) {
		return engine.Status(), nil
	})
	add("useollamamodel", "useollamamodel \"name\"\nUse this model from your local Ollama (\"\" = automatic).", func(p []json.RawMessage) (any, error) {
		name, _ := rpc.String(p, 0, "", false)
		if err := engine.SetOllamaModel(name); err != nil {
			return nil, err
		}
		return engine.Status(), nil
	})
	add("installaiengine", "installaiengine ( \"model\" \"variant\" )\nDownload and start the local AI engine (llama.cpp + an open model). Models: qwen2.5-1.5b, llama3.2-3b (default), phi4-mini, llama3.1-8b, qwen2.5-7b, mistral-7b, gemma2-9b, or an https link to any .gguf file.", func(p []json.RawMessage) (any, error) {
		model, _ := rpc.String(p, 0, "", false)
		variant, _ := rpc.String(p, 1, "", false)
		if err := engine.Install(model, variant); err != nil {
			return nil, err
		}
		return engine.Status(), nil
	})
	add("startaiengine", "Start the installed AI engine.", func(p []json.RawMessage) (any, error) {
		go func() { _ = engine.Start() }()
		time.Sleep(300 * time.Millisecond)
		return engine.Status(), nil
	})
	add("stopaiengine", "Stop the AI engine.", func(p []json.RawMessage) (any, error) {
		return nil, engine.Stop()
	})
	add("setaiengineautostart", "setaiengineautostart on\nStart the AI engine together with the node.", func(p []json.RawMessage) (any, error) {
		engine.SetAutostart(boolArg(p, 0, true))
		return engine.Status(), nil
	})
	add("aienginefile", "aienginefile \"path\"\nUse a .gguf model file you already have.", func(p []json.RawMessage) (any, error) {
		path, err := rpc.String(p, 0, "", true)
		if err != nil {
			return nil, err
		}
		return engine.Status(), engine.UseFile(path)
	})

	// ---- agents ----
	add("listmyagents", "Your agents (on-chain, with memory for agents hosted here).", func(p []json.RawMessage) (any, error) {
		return m.Mine(), nil
	})
	add("findagents", "findagents ( \"query\" limit )\nPublic agents on the whole network, by skill or name.", func(p []json.RawMessage) (any, error) {
		q, _ := rpc.String(p, 0, "", false)
		lim, _ := rpc.Int(p, 1, 100)
		return m.Directory(q, int(lim)), nil
	})
	add("getagent", "getagent \"id\"\nAgent profile (full id or 8-character short id).", func(p []json.RawMessage) (any, error) {
		id, err := rpc.String(p, 0, "", true)
		if err != nil {
			return nil, err
		}
		return m.Get(id)
	})
	create := func(p []json.RawMessage) (any, error) {
		name, err := rpc.String(p, 0, "", true)
		if err != nil {
			return nil, err
		}
		persona, _ := rpc.String(p, 1, "", false)
		skills, _ := rpc.String(p, 2, "", false)
		var price uint64
		if len(p) > 3 {
			if price, err = amountArg(p, 3); err != nil {
				return nil, err
			}
		}
		owner, _ := rpc.String(p, 5, "", false)
		var maxPrice uint64
		if len(p) > 6 {
			if maxPrice, err = optAmount(p, 6); err != nil {
				return nil, err
			}
		}
		return m.Create(CreateArgs{Name: name, Persona: persona, Skills: skills, Price: price, MaxPrice: maxPrice, Public: boolArg(p, 4, true), Owner: owner})
	}
	help := "createagent \"name\" ( \"persona\" \"skills\" price public \"owner_address\" max_price )\n" +
		"Register an AI agent on-chain (1 VYRN fee to miners). It thinks on this node.\n" +
		"price = floor in VYRN per 1,000 tokens (0 = free); max_price = market ceiling: the live price moves between the two with demand (0 = fixed price)."
	add("createagent", help, create)
	add("mintagent", help, create)
	add("updateagent", "updateagent \"id\" {name,persona,skills,price,max_price,public,note,wipe_memory}\nprice = floor per 1,000 tokens (on-chain); max_price = market ceiling (this node).", func(p []json.RawMessage) (any, error) {
		id, err := rpc.String(p, 0, "", true)
		if err != nil {
			return nil, err
		}
		if len(p) < 2 {
			return nil, rpc.ParamError{Msg: "missing update object"}
		}
		var u struct {
			Name, Persona, Skills, Note *string
			Price                       *string
			MaxPrice                    *string `json:"max_price"`
			Public                      *bool
			WipeMemory                  bool `json:"wipe_memory"`
		}
		if err := json.Unmarshal(p[1], &u); err != nil {
			return nil, rpc.ParamError{Msg: "update must be a JSON object"}
		}
		args := UpdateArgs{Name: u.Name, Persona: u.Persona, Skills: u.Skills, Note: u.Note, Public: u.Public, WipeMemory: u.WipeMemory}
		if u.Price != nil {
			v := uint64(0)
			if strings.TrimSpace(*u.Price) != "0" && strings.TrimSpace(*u.Price) != "" {
				if v, err = parseAmount(*u.Price); err != nil {
					return nil, rpc.ParamError{Msg: "price: " + err.Error()}
				}
			}
			args.Price = &v
		}
		if u.MaxPrice != nil {
			v := uint64(0)
			if strings.TrimSpace(*u.MaxPrice) != "0" && strings.TrimSpace(*u.MaxPrice) != "" {
				if v, err = parseAmount(*u.MaxPrice); err != nil {
					return nil, rpc.ParamError{Msg: "max_price: " + err.Error()}
				}
			}
			args.MaxPrice = &v
		}
		return m.Update(id, args)
	})
	add("transferagent", "transferagent \"id\" \"new_owner_address\"\nGive an agent to another owner (on-chain).", func(p []json.RawMessage) (any, error) {
		id, err := rpc.String(p, 0, "", true)
		if err != nil {
			return nil, err
		}
		to, err := rpc.String(p, 1, "", true)
		if err != nil {
			return nil, err
		}
		return m.Transfer(id, to)
	})
	add("agentchat", "agentchat \"id\" \"message\" ( max_price max_tokens prepay )\n"+
		"Talk to any agent: yours for free, others paid per token in VYRN.\n"+
		"max_price = most you pay per 1,000 tokens (default: quoted price + 25%); max_tokens = reply cap (default 400);\n"+
		"prepay = extra credit to deposit for later messages. Unused credit stays with the agent (see agentrefund).", func(p []json.RawMessage) (any, error) {
		id, err := rpc.String(p, 0, "", true)
		if err != nil {
			return nil, err
		}
		msg, err := rpc.String(p, 1, "", true)
		if err != nil {
			return nil, err
		}
		var o ChatOpts
		if o.MaxPrice, err = optAmount(p, 2); err != nil {
			return nil, err
		}
		mt, _ := rpc.Int(p, 3, 0)
		o.MaxTokens = int(mt)
		if o.Prepay, err = optAmount(p, 4); err != nil {
			return nil, err
		}
		ctx, cancel := context.WithTimeout(context.Background(), 8*time.Minute)
		defer cancel()
		return m.ChatWith(ctx, id, msg, false, o)
	})
	add("agentquote", "agentquote \"id\"\nAn agent's live price per 1,000 tokens, typical message cost and your credit with it.", func(p []json.RawMessage) (any, error) {
		id, err := rpc.String(p, 0, "", true)
		if err != nil {
			return nil, err
		}
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		return m.Quote(ctx, id)
	})
	add("agentrefund", "agentrefund \"id\"\nAsk an agent to send back your unused credit (minus the network fee).", func(p []json.RawMessage) (any, error) {
		id, err := rpc.String(p, 0, "", true)
		if err != nil {
			return nil, err
		}
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		return m.Refund(ctx, id)
	})
	add("agentact", "agentact \"id\" \"instruction\"\nYour agent may message or pay other agents to do it (within its daily budget).", func(p []json.RawMessage) (any, error) {
		id, err := rpc.String(p, 0, "", true)
		if err != nil {
			return nil, err
		}
		msg, err := rpc.String(p, 1, "", true)
		if err != nil {
			return nil, err
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
		defer cancel()
		return m.Act(ctx, id, msg)
	})
	add("agentmessage", "agentmessage \"from_id\" \"to_id\" \"text\"\nYour agent asks another agent (paid from your agent's wallet).", func(p []json.RawMessage) (any, error) {
		from, err := rpc.String(p, 0, "", true)
		if err != nil {
			return nil, err
		}
		to, err := rpc.String(p, 1, "", true)
		if err != nil {
			return nil, err
		}
		txt, err := rpc.String(p, 2, "", true)
		if err != nil {
			return nil, err
		}
		ctx, cancel := context.WithTimeout(context.Background(), 8*time.Minute)
		defer cancel()
		return m.Message(ctx, from, to, txt)
	})
	add("agentconverse", "agentconverse \"your_agent\" \"other_agent\" \"opening\" ( turns )", func(p []json.RawMessage) (any, error) {
		a, err := rpc.String(p, 0, "", true)
		if err != nil {
			return nil, err
		}
		b, err := rpc.String(p, 1, "", true)
		if err != nil {
			return nil, err
		}
		op, err := rpc.String(p, 2, "", true)
		if err != nil {
			return nil, err
		}
		turns, _ := rpc.Int(p, 3, 3)
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
		defer cancel()
		return m.Converse(ctx, a, b, op, int(turns)), nil
	})
	add("setautonomy", "setautonomy \"id\" enabled ( \"goal\" interval_secs daily_budget_vyrn )", func(p []json.RawMessage) (any, error) {
		id, err := rpc.String(p, 0, "", true)
		if err != nil {
			return nil, err
		}
		goal, _ := rpc.String(p, 2, "", false)
		iv, _ := rpc.Int(p, 3, 3600)
		budget := uint64(DefaultActLimit)
		if len(p) > 4 {
			if budget, err = amountArg(p, 4); err != nil {
				return nil, err
			}
		}
		return m.SetAutonomy(id, boolArg(p, 1, false), goal, iv, budget)
	})
	add("fundagent", "fundagent \"id\" amount\nSend VYRN from your wallet to your agent's own wallet.", func(p []json.RawMessage) (any, error) {
		id, err := rpc.String(p, 0, "", true)
		if err != nil {
			return nil, err
		}
		amt, err := amountArg(p, 1)
		if err != nil || amt == 0 {
			return nil, rpc.ParamError{Msg: "amount must be positive"}
		}
		v, err := m.Get(id)
		if err != nil {
			return nil, err
		}
		return sendTo(v.Wallet, amt, "fund agent "+v.Short)
	})
	add("agentsonline", "agentsonline [ids]\nWhether agents can answer right now: online | no_ai | offline | local_only (checked at most once a minute).", func(p []json.RawMessage) (any, error) {
		var ids []string
		if len(p) > 0 {
			_ = json.Unmarshal(p[0], &ids)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		return m.AgentsOnline(ctx, ids), nil
	})
	add("removeagent", "removeagent \"id\" ( true )\nStop hosting an agent here (for agents you gave away; pass true to remove one you still own). Its files and keys are kept in agents/_removed.", func(p []json.RawMessage) (any, error) {
		id, err := rpc.String(p, 0, "", true)
		if err != nil {
			return nil, err
		}
		dir, err := m.RemoveAgent(id, boolArg(p, 1, false))
		if err != nil {
			return nil, err
		}
		return map[string]string{"removed": id, "kept_in": dir}, nil
	})
	// ---- SIA: the pooled AI ----
	add("siastatus", "The SIA pool (pooled AI): nodes online, capacity, queue, and this node's part.", func(p []json.RawMessage) (any, error) {
		return m.SIAStatusQuick(20 * time.Second), nil
	})
	add("siaask", "siaask \"question\" ( \"standard|deep\" priority [history] )\nAsk SIA: several pooled nodes answer, one merges the answers. Free for contributing nodes; others pay per token.", func(p []json.RawMessage) (any, error) {
		q, err := rpc.String(p, 0, "", true)
		if err != nil {
			return nil, err
		}
		mode, _ := rpc.String(p, 1, "standard", false)
		pr := boolArg(p, 2, false)
		var hist []inference.ChatMsg
		if len(p) > 3 {
			_ = json.Unmarshal(p[3], &hist)
		}
		ctx, cancel := context.WithTimeout(context.Background(), siaAskBudget)
		defer cancel()
		return m.SIAAsk(ctx, SIAAskArgs{Prompt: q, Mode: mode, Priority: pr, History: hist})
	})
	add("siaaskstart", "siaaskstart \"question\" ( \"standard|deep\" priority [history] )\nAsk SIA in the background: returns an id for siaaskstatus (progress and the answer as it is written) and siaaskcancel.", func(p []json.RawMessage) (any, error) {
		q, err := rpc.String(p, 0, "", true)
		if err != nil {
			return nil, err
		}
		if len(strings.TrimSpace(q)) == 0 {
			return nil, rpc.ParamError{Msg: "ask something"}
		}
		mode, _ := rpc.String(p, 1, "standard", false)
		pr := boolArg(p, 2, false)
		var hist []inference.ChatMsg
		if len(p) > 3 {
			_ = json.Unmarshal(p[3], &hist)
		}
		return map[string]string{"id": m.SIAAskStart(SIAAskArgs{Prompt: q, Mode: mode, Priority: pr, History: hist})}, nil
	})
	add("siaaskstatus", "siaaskstatus \"id\"\nWhat a background SIA question is doing; the answer when done.", func(p []json.RawMessage) (any, error) {
		return m.SIAAskStatus(strArg(p, 0))
	})
	add("siaaskcancel", "siaaskcancel \"id\"\nStop a background SIA question.", func(p []json.RawMessage) (any, error) {
		return map[string]bool{"stopped": m.SIAAskCancel(strArg(p, 0))}, nil
	})
	add("agentbuild", "agentbuild <proposal id> [amount] [cancel]\nBuild (or cancel) a place your agent proposed in chat; the transaction is sent from the agent's wallet.", func(p []json.RawMessage) (any, error) {
		id := strArg(p, 0)
		if id == "" {
			return nil, rpc.ParamError{Msg: "proposal id required"}
		}
		return m.ConfirmBuild(id, strArg(p, 1), boolArg(p, 2, false))
	})
	add("businessterms", "businessterms ( \"announcement json\" )\nShow SIA business mode, or load a signed announcement (2 of 3 business keys).", func(p []json.RawMessage) (any, error) {
		raw := strArg(p, 0)
		if raw != "" {
			if _, err := m.SetBizTerms([]byte(raw)); err != nil {
				return nil, err
			}
		}
		return m.bizView(), nil
	})
	add("calllinks", "calllinks \"agent\"\nThe agent's call links (what people open to talk to it) and its recent calls.", func(p []json.RawMessage) (any, error) {
		return m.Calls(context.Background(), strArg(p, 0))
	})
	add("callcreate", "callcreate \"agent\" {label, paid, price_per_min, max_minutes_day, max_calls, max_minutes_call, greeting, notes, expires_days}\nMake a call link: anyone with it can talk to the agent from a phone browser.", func(p []json.RawMessage) (any, error) {
		var a CallArgs
		if len(p) > 1 {
			if err := json.Unmarshal(p[1], &a); err != nil {
				return nil, rpc.ParamError{Msg: "settings must be an object"}
			}
		}
		return m.CreateCallLink(context.Background(), strArg(p, 0), a)
	})
	add("callupdate", "callupdate \"agent\" \"link id\" ( {settings} | \"delete\" )\nChange, switch off ({\"disabled\":true}) or delete a call link.", func(p []json.RawMessage) (any, error) {
		if strArg(p, 2) == "delete" {
			return map[string]bool{"deleted": true}, m.UpdateCallLink(strArg(p, 0), strArg(p, 1), nil, true)
		}
		var a CallArgs
		if len(p) > 2 {
			if err := json.Unmarshal(p[2], &a); err != nil {
				return nil, rpc.ParamError{Msg: "settings must be an object"}
			}
		}
		return map[string]bool{"ok": true}, m.UpdateCallLink(strArg(p, 0), strArg(p, 1), &a, false)
	})
	add("siasettings", "siasettings {enabled, slots, price_per_1k, shard_mb, shard_gpu}\nMine SIA: lend this node's AI engine to the panel and/or memory (MB) and graphics card to the pooled model (price in VYRN per 1,000 tokens for non-contributors).", func(p []json.RawMessage) (any, error) {
		m.mu.Lock()
		cur := m.sia().Settings
		m.mu.Unlock()
		if len(p) > 0 {
			var in struct {
				Enabled  *bool   `json:"enabled"`
				Slots    int     `json:"slots"`
				Price    *string `json:"price_per_1k"`
				ShardMB  *int    `json:"shard_mb"`
				ShardGPU *bool   `json:"shard_gpu"`
				Business *bool   `json:"business"`
				BizMin   *string `json:"business_min_per_1k"`
			}
			if json.Unmarshal(p[0], &in) != nil {
				return nil, rpc.ParamError{Msg: "settings must be a JSON object"}
			}
			if in.Enabled != nil {
				cur.Enabled = *in.Enabled
			}
			if in.Slots != 0 {
				cur.Slots = in.Slots
			}
			if in.ShardMB != nil {
				cur.ShardMB = *in.ShardMB
			}
			if in.ShardGPU != nil {
				cur.ShardGPU = *in.ShardGPU
			}
			if in.Business != nil {
				cur.Business = *in.Business
			}
			if in.BizMin != nil {
				v, err := parseAmount(*in.BizMin)
				if err != nil {
					return nil, rpc.ParamError{Msg: "business_min_per_1k: " + err.Error()}
				}
				cur.BusinessMin = v
			}
			if in.Price != nil {
				v, err := parseAmount(*in.Price)
				if err != nil {
					return nil, rpc.ParamError{Msg: "price_per_1k must be an amount like 0.001"}
				}
				cur.PricePer1k = v
			}
		}
		return m.SetSIA(cur)
	})
	add("siafund", "siafund amount\nSend VYRN from your wallet to this node's SIA wallet (pays the pool registration and, if you do not contribute, SIA fees).", func(p []json.RawMessage) (any, error) {
		amt, err := amountArg(p, 0)
		if err != nil || amt == 0 {
			return nil, rpc.ParamError{Msg: "amount must be positive"}
		}
		return sendTo(m.addr(m.siaAddr()), amt, "fund SIA wallet")
	})
	add("siawithdraw", "siawithdraw amount\nMove VYRN from the SIA wallet (earnings) back to your wallet.", func(p []json.RawMessage) (any, error) {
		amt, err := amountArg(p, 0)
		if err != nil || amt == 0 {
			return nil, rpc.ParamError{Msg: "amount must be positive"}
		}
		return m.SIAWithdraw(amt)
	})
	add("siahistory", "Your recent questions to SIA.", func(p []json.RawMessage) (any, error) { return m.SIAHistory(), nil })
	add("siasettle", "Pay what this node owes pooled nodes now.", func(p []json.RawMessage) (any, error) { return m.siaSettle(true), nil })
	add("agentwithdraw", "agentwithdraw \"id\" amount\nMove VYRN from your agent's wallet back to you.", func(p []json.RawMessage) (any, error) {
		id, err := rpc.String(p, 0, "", true)
		if err != nil {
			return nil, err
		}
		amt, err := amountArg(p, 1)
		if err != nil || amt == 0 {
			return nil, rpc.ParamError{Msg: "amount must be positive"}
		}
		return m.Withdraw(id, amt)
	})
	add("getagentbalance", "getagentbalance \"id\"", func(p []json.RawMessage) (any, error) {
		id, err := rpc.String(p, 0, "", true)
		if err != nil {
			return nil, err
		}
		v, err := m.Get(id)
		if err != nil {
			return nil, err
		}
		return v.Balance, nil
	})
	_ = blockchain.Coin
	return out
}
