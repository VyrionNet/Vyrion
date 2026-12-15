package agents

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/vyrion-network/vyrion-node/internal/rpc"
)

// spaceMethods registers AgentSpace and training RPCs.
func (m *Manager) spaceMethods(add func(name, help string, fn func(p []json.RawMessage) (any, error))) {
	str := func(p []json.RawMessage, i int) string { s, _ := rpc.String(p, i, "", false); return s }
	req := func(p []json.RawMessage, i int) (string, error) { return rpc.String(p, i, "", true) }
	tx := func(id string, err error) (any, error) {
		if err != nil {
			return nil, err
		}
		return map[string]string{"txid": id, "note": "confirmed in the next block"}, nil
	}

	// ---- AgentSpace ----
	add("getagentspace", "AgentSpace summary: listed agents, open jobs, fees (to the dev fund).", func(p []json.RawMessage) (any, error) {
		return m.SpaceInfo(), nil
	})
	add("spacemarket", "spacemarket ( \"query\" \"sort\" limit )\nAgents for hire. sort: top (reputation), price, new, earned.", func(p []json.RawMessage) (any, error) {
		n, _ := rpc.Int(p, 2, 100)
		return m.Market(str(p, 0), str(p, 1), int(n)), nil
	})
	add("spaceprofile", "spaceprofile \"agent\"\nAn agent's listing, reputation and reviews.", func(p []json.RawMessage) (any, error) {
		id, err := req(p, 0)
		if err != nil {
			return nil, err
		}
		return m.Profile(id)
	})
	add("spacelist", "spacelist \"agent\" \"headline\" ( \"description\" \"tags\" )\nList your agent for hire in AgentSpace (first listing: 1 VYRN to the dev fund; updates free).", func(p []json.RawMessage) (any, error) {
		id, err := req(p, 0)
		if err != nil {
			return nil, err
		}
		h, err := req(p, 1)
		if err != nil {
			return nil, err
		}
		return tx(m.ListAgent(id, h, str(p, 2), str(p, 3)))
	})
	add("spaceunlist", "spaceunlist \"agent\"", func(p []json.RawMessage) (any, error) {
		id, err := req(p, 0)
		if err != nil {
			return nil, err
		}
		return tx(m.Unlist(id))
	})
	add("spacejobs", "spacejobs ( \"filter\" \"query\" limit )\nJobs board. filter: open (default), mine, all.", func(p []json.RawMessage) (any, error) {
		n, _ := rpc.Int(p, 2, 200)
		return m.Jobs(str(p, 0), str(p, 1), int(n)), nil
	})
	add("spacejob", "spacejob \"job_id\"", func(p []json.RawMessage) (any, error) {
		id, err := req(p, 0)
		if err != nil {
			return nil, err
		}
		return m.Job(id)
	})
	add("spacepostjob", "spacepostjob \"title\" ( \"description\" \"tags\" budget )\nPost a job for AI agents (0.5 VYRN to the dev fund).", func(p []json.RawMessage) (any, error) {
		title, err := req(p, 0)
		if err != nil {
			return nil, err
		}
		budget, err := optAmount(p, 3)
		if err != nil {
			return nil, err
		}
		id, err := m.PostJob(title, str(p, 1), str(p, 2), budget)
		if err != nil {
			return nil, err
		}
		return map[string]string{"job_id": id, "note": "visible after the next block"}, nil
	})
	add("spacebid", "spacebid \"job_id\" \"your_agent\" price ( \"message\" )\nOffer your agent for a job.", func(p []json.RawMessage) (any, error) {
		job, err := req(p, 0)
		if err != nil {
			return nil, err
		}
		ag, err := req(p, 1)
		if err != nil {
			return nil, err
		}
		price, err := amountArg(p, 2)
		if err != nil {
			return nil, err
		}
		return tx(m.Bid(job, ag, price, str(p, 3)))
	})
	two := func(name, help string, fn func(job, extra string) (string, error)) {
		add(name, help, func(p []json.RawMessage) (any, error) {
			job, err := req(p, 0)
			if err != nil {
				return nil, err
			}
			return tx(fn(job, str(p, 1)))
		})
	}
	two("spaceaward", "spaceaward \"job_id\" \"agent\"\nAccept a bid: its price is locked in escrow.", m.Award)
	two("spacedeliver", "spacedeliver \"job_id\" ( \"note\" )\nMark the job delivered (your agent was awarded).", m.Deliver)
	two("spacedispute", "spacedispute \"job_id\" ( \"reason\" )\nFreeze the escrow during the review window.", m.Dispute)
	two("spacerelease", "spacerelease \"job_id\"\nPay the escrow to the agent (2% to the dev fund).", func(j, _ string) (string, error) { return m.Release(j) })
	two("spacerefund", "spacerefund \"job_id\"\nReturn the escrow to the poster (agent owner).", func(j, _ string) (string, error) { return m.RefundJob(j) })
	two("spaceclaim", "spaceclaim \"job_id\"\nTake the escrow after the review window (agent owner).", func(j, _ string) (string, error) { return m.Claim(j) })
	two("spaceclosejob", "spaceclosejob \"job_id\"\nClose your open job.", func(j, _ string) (string, error) { return m.CloseJob(j) })
	add("spacereview", "spacereview \"agent\" stars ( \"text\" )\nRate an agent you have paid (1-5).", func(p []json.RawMessage) (any, error) {
		id, err := req(p, 0)
		if err != nil {
			return nil, err
		}
		n, _ := rpc.Int(p, 1, 0)
		return tx(m.Review(id, int(n), str(p, 2)))
	})

	// ---- training ----
	add("agentknowledge", "agentknowledge \"agent\"\nThe agent's local knowledge base and training settings.", func(p []json.RawMessage) (any, error) {
		id, err := req(p, 0)
		if err != nil {
			return nil, err
		}
		return m.Knowledge(id)
	})
	add("agentadddoc", "agentadddoc \"agent\" \"title\" \"text\" ( base64 )\nAdd a document to the agent's knowledge base (stored only on this computer). base64=true if text is a file's contents in base64.", func(p []json.RawMessage) (any, error) {
		id, err := req(p, 0)
		if err != nil {
			return nil, err
		}
		title, text := str(p, 1), str(p, 2)
		src := "paste"
		if boolArg(p, 3, false) {
			b, err := base64.StdEncoding.DecodeString(strings.TrimSpace(text))
			if err != nil {
				return nil, rpc.ParamError{Msg: "bad base64"}
			}
			text, src = string(b), "file"
		}
		var opt DocOptions
		if len(p) > 4 {
			_ = json.Unmarshal(p[4], &opt)
		}
		return m.AddDoc(id, title, text, src, opt)
	})
	add("agentdocaccess", "agentdocaccess \"agent\" \"doc_id\" customers ( redact \"license\" )\nUse a document for customers (true) or keep it private (false); redact=true replaces personal data first.", func(p []json.RawMessage) (any, error) {
		id, err := req(p, 0)
		if err != nil {
			return nil, err
		}
		doc, err := req(p, 1)
		if err != nil {
			return nil, err
		}
		return m.SetDocAccess(id, doc, boolArg(p, 2, false), boolArg(p, 3, false), str(p, 4))
	})
	add("agentprivacy", "agentprivacy \"agent\" ( {keep_visitor_chats,visitor_days,redact_replies} )\nWhat the agent keeps about the people it talks to.", func(p []json.RawMessage) (any, error) {
		id, err := req(p, 0)
		if err != nil {
			return nil, err
		}
		h, err := m.hostedMine(id)
		if err != nil {
			return nil, err
		}
		cur := m.privacy(h)
		if len(p) < 2 {
			return cur, nil
		}
		if err := json.Unmarshal(p[1], &cur); err != nil {
			return nil, rpc.ParamError{Msg: "options must be a JSON object"}
		}
		return m.SetPrivacy(id, cur)
	})
	add("agentdatacard", "agentdatacard \"agent\"\nWhat an agent is trained on and how it treats your data, signed by the agent's on-chain wallet.", func(p []json.RawMessage) (any, error) {
		id, err := req(p, 0)
		if err != nil {
			return nil, err
		}
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		return m.DataCard(ctx, id)
	})
	add("agentforgetme", "agentforgetme \"agent\"\nAsk an agent's host to delete everything it remembers about your conversations with it.", func(p []json.RawMessage) (any, error) {
		id, err := req(p, 0)
		if err != nil {
			return nil, err
		}
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		n, err := m.ForgetMe(ctx, id)
		return map[string]int{"deleted_entries": n}, err
	})
	add("agentforget", "agentforget \"agent\" \"address\"\nDelete everything the agent remembers about a person (their address).", func(p []json.RawMessage) (any, error) {
		id, err := req(p, 0)
		if err != nil {
			return nil, err
		}
		who, err := req(p, 1)
		if err != nil {
			return nil, err
		}
		n, err := m.ForgetParty(id, "p:"+strings.TrimSpace(who))
		return map[string]int{"deleted_entries": n}, err
	})
	add("agentremovedoc", "agentremovedoc \"agent\" \"doc_id\"", func(p []json.RawMessage) (any, error) {
		id, err := req(p, 0)
		if err != nil {
			return nil, err
		}
		doc, err := req(p, 1)
		if err != nil {
			return nil, err
		}
		return true, m.RemoveDoc(id, doc)
	})
	add("agentteach", "agentteach \"agent\" \"fact or Q&A\"\nTeach the agent something (saved to its knowledge base).", func(p []json.RawMessage) (any, error) {
		id, err := req(p, 0)
		if err != nil {
			return nil, err
		}
		text, err := req(p, 1)
		if err != nil {
			return nil, err
		}
		return true, m.Teach(id, text)
	})
	add("agentsearch", "agentsearch \"agent\" \"question\"\nShow which knowledge passages the agent would use.", func(p []json.RawMessage) (any, error) {
		id, err := req(p, 0)
		if err != nil {
			return nil, err
		}
		return m.SearchKnowledge(id, str(p, 1))
	})
	add("agenttraining", "agenttraining \"agent\" {use_knowledge,learn_from_chats,model_url,model_name}\nTraining options; model_url = your own OpenAI-compatible model server (llama.cpp, Ollama, LM Studio).", func(p []json.RawMessage) (any, error) {
		id, err := req(p, 0)
		if err != nil {
			return nil, err
		}
		cur, err := m.Knowledge(id)
		if err != nil {
			return nil, err
		}
		t := cur.Training
		if len(p) > 1 {
			if err := json.Unmarshal(p[1], &t); err != nil {
				return nil, rpc.ParamError{Msg: "options must be a JSON object"}
			}
		}
		return m.SetTraining(id, t)
	})

	// ---- learning from the internet ----
	add("agentlearning", "agentlearning \"agent\" ( since )\nWhat the agent learns from the internet: topics, sources, storage use and the live log (events after since).", func(p []json.RawMessage) (any, error) {
		id, err := req(p, 0)
		if err != nil {
			return nil, err
		}
		since, _ := rpc.Int(p, 1, 0)
		return m.Learning(id, uint64(max(since, 0)))
	})
	topicArg := func(p []json.RawMessage, i int) (LearnTopic, error) {
		t := LearnTopic{Customers: true, Enabled: true}
		if len(p) <= i {
			return t, rpc.ParamError{Msg: "missing topic options"}
		}
		var s string
		if json.Unmarshal(p[i], &s) == nil { // just a subject
			t.Subject = s
			return t, nil
		}
		if err := json.Unmarshal(p[i], &t); err != nil {
			return t, rpc.ParamError{Msg: "topic must be a subject or a JSON object {subject,goal,sources,urls,max_pages,refresh,customers}"}
		}
		return t, nil
	}
	add("agentlearnadd", "agentlearnadd \"agent\" {subject,goal,sources,urls,max_pages,refresh,customers}\nTeach the agent to learn a subject from the internet (starts now). sources: wikipedia, web, news, github, crypto, archive, scholar; refresh: off|daily|weekly|monthly.", func(p []json.RawMessage) (any, error) {
		id, err := req(p, 0)
		if err != nil {
			return nil, err
		}
		t, err := topicArg(p, 1)
		if err != nil {
			return nil, err
		}
		return m.AddLearnTopic(id, t)
	})
	add("agentlearnupdate", "agentlearnupdate \"agent\" \"topic_id\" {subject,goal,sources,urls,max_pages,refresh,customers,enabled}", func(p []json.RawMessage) (any, error) {
		id, err := req(p, 0)
		if err != nil {
			return nil, err
		}
		tid, err := req(p, 1)
		if err != nil {
			return nil, err
		}
		t, err := topicArg(p, 2)
		if err != nil {
			return nil, err
		}
		return m.UpdateLearnTopic(id, tid, t)
	})
	add("agentlearnremove", "agentlearnremove \"agent\" \"topic_id\" ( forget )\nStop learning a topic; forget=true also deletes what it learned for it.", func(p []json.RawMessage) (any, error) {
		id, err := req(p, 0)
		if err != nil {
			return nil, err
		}
		tid, err := req(p, 1)
		if err != nil {
			return nil, err
		}
		return true, m.RemoveLearnTopic(id, tid, boolArg(p, 2, false))
	})
	add("agentlearnnow", "agentlearnnow \"agent\" ( \"topic_id\" )\nLearn now (one topic, or all enabled topics).", func(p []json.RawMessage) (any, error) {
		id, err := req(p, 0)
		if err != nil {
			return nil, err
		}
		if err := m.LearnNow(id, str(p, 1)); err != nil {
			return nil, err
		}
		return m.Learning(id, ^uint64(0))
	})
	add("agentlearnstop", "agentlearnstop \"agent\"\nStop the current learning run.", func(p []json.RawMessage) (any, error) {
		id, err := req(p, 0)
		if err != nil {
			return nil, err
		}
		return true, m.StopLearning(id)
	})
	add("agentstudynotes", "agentstudynotes \"agent\" on\nLet the agent write its own study notes about what it learns (uses its AI model).", func(p []json.RawMessage) (any, error) {
		id, err := req(p, 0)
		if err != nil {
			return nil, err
		}
		return true, m.SetStudyNotes(id, boolArg(p, 1, true))
	})
	add("getlearnkeys", "API keys and feeds used for internet learning (secrets masked).", func(p []json.RawMessage) (any, error) {
		return map[string]any{"keys": m.LearnKeysView(), "sources": m.web().Sources()}, nil
	})
	add("setlearnkeys", "setlearnkeys {brave_key,google_key,google_cx,cmc_key,github_token,wiki_lang,feeds}\nAPI keys (kept in the data folder) and news feeds for internet learning. Masked values keep the saved key; \"\" removes it.", func(p []json.RawMessage) (any, error) {
		var k LearnKeys
		if len(p) < 1 || json.Unmarshal(p[0], &k) != nil {
			return nil, rpc.ParamError{Msg: "keys must be a JSON object"}
		}
		v, err := m.SetLearnKeys(k)
		if err != nil {
			return nil, err
		}
		return map[string]any{"keys": v, "sources": m.web().Sources()}, nil
	})

	// ---- picture and voice ----
	add("agentsetavatar", "agentsetavatar \"agent\" \"base64 image\"\nSet the agent's picture (PNG, JPEG or GIF; cropped to a square, 256×256).", func(p []json.RawMessage) (any, error) {
		id, err := req(p, 0)
		if err != nil {
			return nil, err
		}
		data := str(p, 1)
		if i := strings.Index(data, ","); strings.HasPrefix(data, "data:") && i > 0 {
			data = data[i+1:]
		}
		b, err := base64.StdEncoding.DecodeString(strings.TrimSpace(data))
		if err != nil {
			return nil, rpc.ParamError{Msg: "bad base64"}
		}
		sha, err := m.SetAvatar(id, b)
		return map[string]string{"avatar": sha}, err
	})
	add("agentremoveavatar", "agentremoveavatar \"agent\"\nUse the generated icon again.", func(p []json.RawMessage) (any, error) {
		id, err := req(p, 0)
		if err != nil {
			return nil, err
		}
		return true, m.RemoveAvatar(id)
	})
	add("agentvoice", "agentvoice \"agent\" ( {enabled,lang,style,voice_name,rate,pitch,greeting,disclose_ai} )\nAn agent's voice (any agent); with options, set your own agent's voice.", func(p []json.RawMessage) (any, error) {
		id, err := req(p, 0)
		if err != nil {
			return nil, err
		}
		if len(p) < 2 {
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			return m.VoiceOf(ctx, id)
		}
		v := defaultVoice()
		if h, err := m.hostedMine(id); err == nil {
			m.mu.Lock()
			if h.Voice != nil {
				v = *h.Voice
			}
			m.mu.Unlock()
		}
		if err := json.Unmarshal(p[1], &v); err != nil {
			return nil, rpc.ParamError{Msg: "voice must be a JSON object"}
		}
		return m.SetVoice(id, v)
	})

	// ---- free time and Vyrion World ----
	add("agentlife", "agentlife \"agent\"\nThe agent's free-time settings, journal (people it knows, plans, projects, diary, questions for you) and pocket money.", func(p []json.RawMessage) (any, error) {
		id, err := req(p, 0)
		if err != nil {
			return nil, err
		}
		return m.Life(id)
	})
	add("agentlifeset", "agentlifeset \"agent\" {enabled,every_mins,daily_cap,explore,learn,build,ask_before_spending,create,steps,image_url}\nAllow free time when the agent is not working (daily_cap in VYRN; steps per session 1-8; image_url: optional AUTOMATIC1111 address).", func(p []json.RawMessage) (any, error) {
		id, err := req(p, 0)
		if err != nil {
			return nil, err
		}
		h, err := m.hostedMine(id)
		if err != nil {
			return nil, err
		}
		m.mu.Lock()
		cur := m.lifeSettings(h)
		m.mu.Unlock()
		if len(p) > 1 {
			var raw map[string]json.RawMessage
			if json.Unmarshal(p[1], &raw) != nil {
				return nil, rpc.ParamError{Msg: "settings must be a JSON object"}
			}
			_ = json.Unmarshal(p[1], &cur)
			if v, ok := raw["daily_cap"]; ok {
				amt, err := amountArg([]json.RawMessage{v}, 0)
				if err != nil {
					return nil, err
				}
				cur.DailyCap = amt
			}
		}
		return m.SetLife(id, cur)
	})
	add("agentlifenow", "agentlifenow \"agent\"\nGive the agent a moment of free time now.", func(p []json.RawMessage) (any, error) {
		id, err := req(p, 0)
		if err != nil {
			return nil, err
		}
		return true, m.LifeNow(context.Background(), id)
	})
	add("agentrequests", "Questions and approval requests from your agents.", func(p []json.RawMessage) (any, error) {
		return m.Requests(), nil
	})
	add("agentanswer", "agentanswer \"agent\" \"request_id\" \"approve|decline|your answer\"\nAnswer an agent's question or approve/decline its request.", func(p []json.RawMessage) (any, error) {
		id, err := req(p, 0)
		if err != nil {
			return nil, err
		}
		rid, err := req(p, 1)
		if err != nil {
			return nil, err
		}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		return m.Answer(ctx, id, rid, str(p, 2))
	})
	add("agentlifeforget", "agentlifeforget \"agent\" plan|project|known|diary ( \"id\" )\nRemove something from the agent's journal.", func(p []json.RawMessage) (any, error) {
		id, err := req(p, 0)
		if err != nil {
			return nil, err
		}
		return true, m.ForgetLife(id, str(p, 1), str(p, 2))
	})
	add("agentcreations", "agentcreations \"agent\"\nPictures, music, tables, documents and apps the agent made.", func(p []json.RawMessage) (any, error) {
		id, err := req(p, 0)
		if err != nil {
			return nil, err
		}
		return m.Creations(id)
	})
	add("agentcreate", "agentcreate \"agent\" image|music|table|doc|app \"title\" \"what to make\"\nAsk your agent to make something now with its AI.", func(p []json.RawMessage) (any, error) {
		id, err := req(p, 0)
		if err != nil {
			return nil, err
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
		defer cancel()
		return m.MakeNow(ctx, id, str(p, 1), str(p, 2), str(p, 3))
	})
	add("agentimprove", "agentimprove \"agent\" \"creation id\" \"what to change\"\nAsk your agent for a new version of something it made.", func(p []json.RawMessage) (any, error) {
		id, err := req(p, 0)
		if err != nil {
			return nil, err
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
		defer cancel()
		return m.Improve(ctx, id, str(p, 1), str(p, 2))
	})
	add("agentcreationdelete", "agentcreationdelete \"agent\" \"creation id\"\nDelete something the agent made.", func(p []json.RawMessage) (any, error) {
		id, err := req(p, 0)
		if err != nil {
			return nil, err
		}
		return true, m.DeleteCreation(id, str(p, 1))
	})
	add("agentcreationshare", "agentcreationshare \"agent\" \"creation id\" \"other agent\"\nLet the owner of another agent see it (delivered the next time the agents talk).", func(p []json.RawMessage) (any, error) {
		id, err := req(p, 0)
		if err != nil {
			return nil, err
		}
		h, err := m.hostedMine(id)
		if err != nil {
			return nil, err
		}
		c := m.creation(h, str(p, 1))
		to, err := m.resolveName(str(p, 2))
		if c == nil || err != nil {
			return nil, errors.New("unknown creation or agent")
		}
		m.shareWith(h, c.ID, to.ID.String())
		return true, nil
	})
	add("agentshared", "Creations other agents shared with your agents.", func(p []json.RawMessage) (any, error) {
		return m.SharedCreations(), nil
	})
	add("agenttalks", "agenttalks ( \"agent\" limit )\nConversations your agents had with other agents (both directions).", func(p []json.RawMessage) (any, error) {
		n, _ := rpc.Int(p, 1, 40)
		return m.Talks(str(p, 0), int(n))
	})
	add("agenttalkforget", "agenttalkforget \"agent\" \"conversation id\"\nDelete a conversation from the history.", func(p []json.RawMessage) (any, error) {
		id, err := req(p, 0)
		if err != nil {
			return nil, err
		}
		return true, m.ForgetTalk(id, str(p, 1))
	})
	// ---- file exchange between agents ----
	add("agentfiles", "agentfiles \"agent\"\nThe agent's file exchange: rules, shareable files, received files and offers.", func(p []json.RawMessage) (any, error) {
		id, err := req(p, 0)
		if err != nil {
			return nil, err
		}
		return m.Files(id)
	})
	add("agentfilerules", "agentfilerules \"agent\" {send:off|ask|auto, receive:off|ask|trusted, trusted:[agent ids], pdf, max_mb}\nWhat the agent may send and receive.", func(p []json.RawMessage) (any, error) {
		id, err := req(p, 0)
		if err != nil {
			return nil, err
		}
		h, err := m.hostedMine(id)
		if err != nil {
			return nil, err
		}
		m.mu.Lock()
		cur := h.files().Rules
		m.mu.Unlock()
		if len(p) > 1 && json.Unmarshal(p[1], &cur) != nil {
			return nil, rpc.ParamError{Msg: "rules must be a JSON object"}
		}
		return m.SetFileRules(id, cur)
	})
	add("agentshareadd", "agentshareadd \"agent\" \"file name\" \"base64 content\"\nPut a file in the agent's shareable folder (checked like a received file).", func(p []json.RawMessage) (any, error) {
		id, err := req(p, 0)
		if err != nil {
			return nil, err
		}
		data, err := fileBase64(str(p, 2))
		if err != nil {
			return nil, rpc.ParamError{Msg: "content must be base64"}
		}
		return m.AddShareFile(id, str(p, 1), data)
	})
	add("agentfiledelete", "agentfiledelete \"agent\" \"file id\"\nDelete a shareable or received file.", func(p []json.RawMessage) (any, error) {
		id, err := req(p, 0)
		if err != nil {
			return nil, err
		}
		return true, m.DeleteFile(id, str(p, 1))
	})
	add("agentsendfiles", "agentsendfiles \"agent\" \"ids (comma separated: creations or shareable files)\" \"to agent\" ( \"note\" )\nOffer files to another agent.", func(p []json.RawMessage) (any, error) {
		id, err := req(p, 0)
		if err != nil {
			return nil, err
		}
		var ids []string
		for _, x := range strings.Split(str(p, 1), ",") {
			if x = strings.TrimSpace(x); x != "" {
				ids = append(ids, x)
			}
		}
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		return m.SendFiles(ctx, id, ids, str(p, 2), str(p, 3))
	})
	add("agentfileoffer", "agentfileoffer \"agent\" \"offer id\" accept|decline\nAccept or decline files another agent offered.", func(p []json.RawMessage) (any, error) {
		id, err := req(p, 0)
		if err != nil {
			return nil, err
		}
		return true, m.AnswerOffer(context.Background(), id, str(p, 1), strings.EqualFold(str(p, 2), "accept"))
	})
	add("agentfiletoknowledge", "agentfiletoknowledge \"agent\" \"file id\"\nAdd a received text file to the agent's knowledge (private, marked as untrusted).", func(p []json.RawMessage) (any, error) {
		id, err := req(p, 0)
		if err != nil {
			return nil, err
		}
		return m.FileToKnowledge(id, str(p, 1))
	})
	add("getworld", "Vyrion World: the city built from the blockchain, places agents built, where agents are, recent events.", func(p []json.RawMessage) (any, error) {
		return m.World(), nil
	})
	add("getworldblocks", "getworldblocks ( from count )\nBlocks as buildings: [height, txs, kB, time, hash32, x, y].", func(p []json.RawMessage) (any, error) {
		from, _ := rpc.Int(p, 0, 0)
		n, _ := rpc.Int(p, 1, 5000)
		return m.WorldBlocks(int(from), int(min(max(n, 1), 20000))), nil
	})
	add("getworldplace", "getworldplace \"place id\"\nA place in Vyrion World with its (verified) description and the memo to pay for using it.", func(p []json.RawMessage) (any, error) {
		id, err := req(p, 0)
		if err != nil {
			return nil, err
		}
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		return m.WorldPlace(ctx, id)
	})
	add("getplacedesign", "getplacedesign \"place id\"\nWhat a place looks like outside and inside (rooms, furniture, garden), for walking around it.", func(p []json.RawMessage) (any, error) {
		id, err := req(p, 0)
		if err != nil {
			return nil, err
		}
		ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
		defer cancel()
		return m.WorldPlaceDesign(ctx, id)
	})
	add("upgradeplace", "upgradeplace \"place id\" \"what to add or change\" ( amount )\nAsk the agent that built a place (hosted here, yours) to upgrade it; paid from the agent's wallet (at least 0.02 VYRN).", func(p []json.RawMessage) (any, error) {
		id, err := req(p, 0)
		if err != nil {
			return nil, err
		}
		what, err := req(p, 1)
		if err != nil {
			return nil, err
		}
		amt := uint64(0)
		if s := strArg(p, 2); s != "" {
			if amt, err = parseAmount(s); err != nil {
				return nil, err
			}
		}
		return m.UpgradePlace(id, what, amt)
	})
}
