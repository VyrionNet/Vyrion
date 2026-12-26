package chainnode

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/vyrion-network/vyrion-node/internal/blockchain"
	"github.com/vyrion-network/vyrion-node/internal/rpc"
	"github.com/vyrion-network/vyrion-node/internal/wallet"
)

// touchesWallet reports whether t pays from or to one of the addresses in
// mine (for a hash lock: its creator, claimant/refund address or payee).
func (s *Service) touchesWallet(t *blockchain.Tx, mine map[blockchain.AddrHash]uint32) bool {
	if t.Kind == blockchain.TxCoinbase {
		_, ok := mine[t.Payout]
		return ok
	}
	_, from := mine[t.From()]
	_, to := mine[t.To]
	if t.Kind == blockchain.TxLock {
		if t.Lock.Op == blockchain.LockCreate {
			_, r := mine[t.Lock.Refund]
			to = to || r
		} else if p, _, ok := s.lockPayee(t); ok {
			_, to = mine[p]
		}
	}
	return from || to
}

// sinceBlock: listsinceblock (Bitcoin Core's call for exchanges).
func (s *Service) sinceBlock(wal *wallet.Wallet, since string, target int64, removed bool) (any, error) {
	if target < 1 {
		return nil, rpc.ParamError{Msg: "target_confirmations must be at least 1"}
	}
	var after uint64 // transactions in blocks above this height
	var stale []*blockchain.BlockNode
	all := since == ""
	if !all {
		h, err := blockchain.ParseHash(since)
		if err != nil {
			return nil, rpc.ParamError{Msg: "invalid block hash"}
		}
		n := s.Chain.Node(h)
		if n == nil {
			return nil, errors.New("block not found")
		}
		for n != nil && !s.Chain.IsMain(n.Hash) { // reorganized away: back to where it left the best chain
			stale = append(stale, n)
			n = n.Parent
		}
		if n == nil {
			return nil, errors.New("block not found")
		}
		after = n.Height
	}
	txs := []WalletTx{}
	for _, w := range s.walletTxsOf(wal, 0) {
		if all || w.Confirmations == 0 || w.BlockHeight > after {
			txs = append(txs, w)
		}
	}
	res := map[string]any{"transactions": txs}
	if removed && len(stale) > 0 {
		mine := wal.Hashes()
		gone := []TxView{}
		for _, n := range stale {
			b, err := s.Chain.Block(n.Hash)
			if err != nil {
				continue
			}
			for _, t := range b.Txs {
				if !s.touchesWallet(t, mine) {
					continue
				}
				if _, ok := s.Chain.TxLocation(t.ID()); ok {
					continue // confirmed again on the best chain: listed above
				}
				v := s.txView(t, nil, 0)
				v.BlockHash, v.BlockHeight, v.Confirmations = n.Hash.String(), n.Height, -1
				gone = append(gone, v)
			}
		}
		res["removed"] = gone
	}
	tip := s.Chain.Tip()
	last := tip
	if uint64(target) <= tip.Height+1 {
		last = s.Chain.NodeAt(tip.Height + 1 - uint64(target))
	}
	res["lastblock"] = last.Hash.String()
	return res, nil
}

// rawTransfer is an unsigned transfer from createrawtransaction.
func (s *Service) createRaw(wal *wallet.Wallet, p []json.RawMessage) (any, error) {
	from, err := s.addrParam(p, 0)
	if err != nil {
		return nil, err
	}
	to, err := s.addrParam(p, 1)
	if err != nil {
		return nil, err
	}
	amt, err := amountParam(p, 2)
	if err != nil {
		return nil, err
	}
	memo, _ := rpc.String(p, 3, "", false)
	if len(memo) > blockchain.MaxMemoBytes {
		return nil, fmt.Errorf("memo too long (max %d bytes)", blockchain.MaxMemoBytes)
	}
	t := &blockchain.Tx{Kind: blockchain.TxTransfer, Chain: s.P.Magic, To: to, Amount: amt, Message: []byte(memo)}
	known := false
	if wal != nil {
		if pub, ok := wal.PubFor(from); ok && len(pub) > 0 {
			t.PubKey, known = pub, true
		}
	}
	nonce, err := rpc.Int(p, 4, -1)
	if err != nil {
		return nil, err
	}
	if nonce < 0 {
		t.Nonce = s.Mempool.NextNonce(from)
	} else {
		t.Nonce = uint64(nonce)
	}
	var fee uint64
	if len(p) > 5 && string(p[5]) != "null" {
		if fee, err = amountParamZero(p, 5); err != nil {
			return nil, err
		}
	}
	if fee > 0 {
		t.Fee = fee
	} else {
		dual := known && blockchain.IsHybridPub(t.PubKey) && wal.DualNow()
		t.Fee = s.transferFeeFrom(blockchain.IsHybridPub(t.PubKey), dual, memo)
	}
	a := s.Chain.Account(from)
	res := map[string]any{"hex": hex.EncodeToString(t.Bytes()), "from": s.addr(from), "to": s.addr(to),
		"amount": FormatAmount(amt), "fee": FormatAmount(t.Fee), "fee_units": t.Fee, "nonce": t.Nonce,
		"pubkey_known": known, "spendable": FormatAmount(a.Available())}
	if known {
		res["sighash"] = t.SigHash().String()
	} else {
		res["note"] = "the sender's key is not in this wallet: sign with the offline signer (vyrion-cli -wallet ... signoffline) and pass the from address"
	}
	if a.Available() < amt+t.Fee {
		res["warning"] = "the from address does not have enough spendable VYRN right now"
	}
	return res, nil
}

func (s *Service) signRaw(wal *wallet.Wallet, p []json.RawMessage) (any, error) {
	h, err := rpc.String(p, 0, "", true)
	if err != nil {
		return nil, err
	}
	t, err := blockchain.DecodeUnsigned(h, s.P.Magic)
	if err != nil {
		return nil, rpc.ParamError{Msg: err.Error()}
	}
	var from blockchain.AddrHash
	switch {
	case len(t.PubKey) > 0:
		from = t.From()
	case len(p) > 1:
		if from, err = s.addrParam(p, 1); err != nil {
			return nil, err
		}
	default:
		return nil, rpc.ParamError{Msg: "the transaction names no sender: pass the from address as the second parameter"}
	}
	k, err := wal.KeyFor(from)
	if err != nil {
		return nil, err
	}
	if err := blockchain.SignTransfer(t, k, s.Mempool.MinRate()); err != nil {
		return nil, err
	}
	return map[string]any{"hex": hex.EncodeToString(t.Bytes()), "txid": t.ID().String(), "complete": true}, nil
}

// walletRawMethods: listsinceblock and raw transactions (exchanges).
func (s *Service) walletRawMethods(add func(name, help string, fn func(p []json.RawMessage) (any, error)), W func() *wallet.Wallet) {
	add("listsinceblock", "listsinceblock ( \"blockhash\" target_confirmations include_watchonly include_removed )\n"+
		"Wallet transactions in blocks after blockhash plus those still pending, and lastblock: the hash to pass next time "+
		"(target_confirmations-1 blocks below the tip, default 1 = the tip). If blockhash was reorganized away, transactions "+
		"since the fork are listed and \"removed\" holds wallet transactions that are no longer in the best chain.",
		func(p []json.RawMessage) (any, error) {
			since, _ := rpc.String(p, 0, "", false)
			target, err := rpc.Int(p, 1, 1)
			if err != nil {
				return nil, err
			}
			return s.sinceBlock(W(), since, target, boolParam(p, 3, true))
		})
	add("createrawtransaction", "createrawtransaction \"from\" \"to\" amount ( \"memo\" nonce fee )\n"+
		"An unsigned transfer (hex). Nonce defaults to the sender's next nonce (counting pending ones), fee to the wallet's rate. "+
		"Sign with signrawtransactionwithwallet, or offline with vyrion-cli -wallet FILE signoffline; broadcast with sendrawtransaction.",
		func(p []json.RawMessage) (any, error) { return s.createRaw(W(), p) })
	sign := func(p []json.RawMessage) (any, error) { return s.signRaw(W(), p) }
	add("signrawtransactionwithwallet", "signrawtransactionwithwallet \"hex\" ( \"from\" )\n"+
		"Sign a transfer from createrawtransaction with this wallet (must be unlocked). Pass from if the transaction names no sender key.", sign)
	add("signrawtransaction", "signrawtransaction \"hex\" ( \"from\" )\nSame as signrawtransactionwithwallet.", sign)
}
