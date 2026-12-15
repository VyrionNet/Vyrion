package node

import (
	"encoding/json"
	"net/http"
	"time"

	"github.com/vyrion-network/vyrion-node/internal/rpc"
	"github.com/vyrion-network/vyrion-node/internal/wallet"
)

// modelStatus checks the local model server (for the UI's status light).
func (n *Node) modelStatus() map[string]any {
	st := map[string]any{"backend": n.Cfg.ModelBackend, "url": n.Cfg.ModelURL, "model_id": n.Backend.ModelID()}
	if n.Cfg.ModelBackend != "llamacpp" {
		st["ok"], st["detail"] = true, "test model (no GPU needed)"
		return st
	}
	c := http.Client{Timeout: 2 * time.Second}
	resp, err := c.Get(n.Cfg.ModelURL + "/health")
	if err != nil {
		st["ok"], st["detail"] = false, "model server not running at "+n.Cfg.ModelURL
		return st
	}
	resp.Body.Close()
	st["ok"] = resp.StatusCode == 200
	st["detail"] = resp.Status
	return st
}

// WalletMethods adds wallet, agent and UI-support methods.
func (n *Node) WalletMethods() map[string]rpc.Method {
	m := map[string]rpc.Method{}
	add := func(name, help string, fn func(p []json.RawMessage) (any, error)) {
		m[name] = rpc.Method{Help: help, Fn: fn}
	}

	// ---- wallet -------------------------------------------------------------
	n.walletKeyMethods(add, func() *wallet.Wallet { return n.Wallet })
	add("getmodelstatus", "Is the local model server reachable?", func(p []json.RawMessage) (any, error) { return n.modelStatus(), nil })
	add("getminingstats", "getminingstats ( epochs )\nWork per epoch from this node's receipts.", func(p []json.RawMessage) (any, error) {
		k, err := rpc.Int(p, 0, 24)
		if err != nil {
			return nil, err
		}
		cur := n.CurrentEpoch()
		var rows []map[string]any
		for e := cur; e > cur-k && e >= 0; e-- {
			rs := n.Store.Receipts(e)
			tok := 0
			for _, r := range rs {
				tok += r.NumTokens
			}
			row := map[string]any{"epoch": e, "jobs": len(rs), "tokens": tok}
			if v, ok := n.Validated(e); ok {
				row["validation"] = v
			}
			rows = append(rows, row)
		}
		return rows, nil
	})

	return m
}

// walletKeyMethods are the wallet file methods (labels, passphrase, backup,
// address book) for the wallet W returns.
func (n *Node) walletKeyMethods(add func(name, help string, fn func(p []json.RawMessage) (any, error)), W func() *wallet.Wallet) {
	add("setlabel", "setlabel \"address\" \"label\"\nLabel one of your addresses or an address-book entry.", func(p []json.RawMessage) (any, error) {
		a, err := rpc.String(p, 0, "", true)
		if err != nil {
			return nil, err
		}
		l, err := rpc.String(p, 1, "", false)
		if err != nil {
			return nil, err
		}
		return nil, W().SetLabel(a, l)
	})
	add("settxlabel", "settxlabel \"txid\" \"label\"", func(p []json.RawMessage) (any, error) {
		id, err := rpc.String(p, 0, "", true)
		if err != nil {
			return nil, err
		}
		l, _ := rpc.String(p, 1, "", false)
		return nil, W().SetTxLabel(id, l)
	})
	add("encryptwallet", "encryptwallet \"passphrase\"\nEncrypt the wallet key (then it is locked).", func(p []json.RawMessage) (any, error) {
		pass, err := rpc.String(p, 0, "", true)
		if err != nil {
			return nil, err
		}
		if err := W().Encrypt(pass); err != nil {
			return nil, err
		}
		return "wallet encrypted; back it up again now (old backups are unencrypted)", nil
	})
	add("walletpassphrase", "walletpassphrase \"passphrase\" timeout\nUnlock for timeout seconds.", func(p []json.RawMessage) (any, error) {
		pass, err := rpc.String(p, 0, "", true)
		if err != nil {
			return nil, err
		}
		secs, err := rpc.Int(p, 1, 300)
		if err != nil {
			return nil, err
		}
		return nil, W().Unlock(pass, secs)
	})
	add("walletlock", "Lock the wallet now.", func(p []json.RawMessage) (any, error) { return nil, W().Lock() })
	add("walletpassphrasechange", "walletpassphrasechange \"old\" \"new\"", func(p []json.RawMessage) (any, error) {
		o, err := rpc.String(p, 0, "", true)
		if err != nil {
			return nil, err
		}
		nw, err := rpc.String(p, 1, "", true)
		if err != nil {
			return nil, err
		}
		return nil, W().ChangePassphrase(o, nw)
	})
	add("backupwallet", "backupwallet \"destination\"\nCopy wallet.dat to a file or folder.", func(p []json.RawMessage) (any, error) {
		dst, err := rpc.String(p, 0, "", true)
		if err != nil {
			return nil, err
		}
		return nil, W().Backup(dst)
	})
	add("dumpseed", "Show the wallet's secret key (unlocked only). Anyone with it controls your funds.", func(p []json.RawMessage) (any, error) {
		return W().Seed()
	})
	add("listaddressbook", "Saved sending addresses.", func(p []json.RawMessage) (any, error) { return W().Book(), nil })
	add("addaddressbook", "addaddressbook \"address\" \"label\"", func(p []json.RawMessage) (any, error) {
		a, err := rpc.String(p, 0, "", true)
		if err != nil {
			return nil, err
		}
		l, _ := rpc.String(p, 1, "", false)
		return W().AddBook(a, l)
	})
	add("removeaddressbook", "removeaddressbook \"address\"", func(p []json.RawMessage) (any, error) {
		a, err := rpc.String(p, 0, "", true)
		if err != nil {
			return nil, err
		}
		return nil, W().RemoveBook(a)
	})
}

// WalletKeyMethodsFor are walletKeyMethods acting on w.
func (n *Node) WalletKeyMethodsFor(w *wallet.Wallet) map[string]rpc.Method {
	m := map[string]rpc.Method{}
	n.walletKeyMethods(func(name, help string, fn func(p []json.RawMessage) (any, error)) {
		m[name] = rpc.Method{Help: help, Fn: fn}
	}, func() *wallet.Wallet { return w })
	return m
}
