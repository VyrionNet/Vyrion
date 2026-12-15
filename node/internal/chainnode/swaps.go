package chainnode

// Atomic swaps VYRN <-> DOGE (internal/swap): the node side. The adapter
// below goes through the same createlock / claimlock / refundlock code as the
// RPCs, so every wallet safety check applies to swaps too.

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/vyrion-network/vyrion-node/internal/blockchain"
	"github.com/vyrion-network/vyrion-node/internal/doge"
	"github.com/vyrion-network/vyrion-node/internal/rpc"
	"github.com/vyrion-network/vyrion-node/internal/swap"
	"github.com/vyrion-network/vyrion-node/internal/wallet"
)

// SwapVyrion implements swap.Vyrion for the node's default wallet.
type SwapVyrion struct{ S *Service }

func (a SwapVyrion) w() *wallet.Wallet { return a.S.Wallet }

func (a SwapVyrion) Network() string { return a.S.P.Name }
func (a SwapVyrion) Unlocked() bool  { return a.w() != nil && !a.w().Info().Locked }
func (a SwapVyrion) Format(u uint64) string {
	s := FormatAmount(u)
	s = strings.TrimRight(strings.TrimRight(s, "0"), ".")
	return s
}

func (a SwapVyrion) NewSecret() ([32]byte, error) {
	used := a.S.lockHashes()
	_, _, h, err := a.w().NewLockSecret(func(h [32]byte) bool { return used[h] })
	return h, err
}

func (a SwapVyrion) Secret(h [32]byte) ([32]byte, error) {
	_, s, ok, err := a.w().FindLockSecret(h)
	if err != nil {
		return s, err
	}
	if !ok {
		return s, errors.New("the swap secret is not in this wallet")
	}
	return s, nil
}

func (a SwapVyrion) Address() (string, error) {
	d := a.w().DefaultAddress()
	if d == "" {
		return "", errors.New("the wallet has no address")
	}
	return d, nil
}

func (a SwapVyrion) ValidAddress(s string) bool {
	_, err := blockchain.DecodeAddress(s, a.S.P.AddrVersion)
	return err == nil
}

func (a SwapVyrion) IsMine(s string) bool {
	h, err := blockchain.DecodeAddress(s, a.S.P.AddrVersion)
	if err != nil {
		return false
	}
	_, ok := a.w().Hashes()[h]
	return ok
}

// Spendable is the most one wallet address can pay (a lock is paid from one).
func (a SwapVyrion) Spendable() uint64 {
	q := a.w().QuantumHashes()
	var best uint64
	for h := range a.w().Hashes() {
		if !a.S.spendableFrom(q[h]) {
			continue
		}
		acct := a.S.Chain.Account(h)
		av := acct.Available() - min(acct.Available(), a.S.Mempool.PendingOut(h))
		best = max(best, av)
	}
	return best
}

func (a SwapVyrion) MaxLock() uint64 {
	if v := a.S.LockMaxAmount.Load(); v > 0 {
		return v
	}
	return DefaultLockMaxAmount
}

func params(v ...any) []json.RawMessage {
	out := make([]json.RawMessage, len(v))
	for i, x := range v {
		out[i], _ = json.Marshal(x)
	}
	return out
}

func (a SwapVyrion) CreateLock(claim string, amount uint64, hash [32]byte, secs int64, refund string) (string, error) {
	r, err := a.S.createLock(a.w(), params(claim, FormatAmount(amount), hex.EncodeToString(hash[:]), float64(secs)/3600, refund, false))
	if err != nil {
		return "", err
	}
	return r.(map[string]any)["lock_id"].(string), nil
}

func (a SwapVyrion) info(id blockchain.Hash) (swap.LockInfo, bool) {
	v, err := a.S.lockView(id)
	if err != nil {
		return swap.LockInfo{}, false
	}
	li := swap.LockInfo{ID: id.String(), Status: v["status"].(string), Amount: v["amount_units"].(uint64), Claim: v["claim_address"].(string)}
	if h, err := hex.DecodeString(v["hash"].(string)); err == nil {
		copy(li.Hash[:], h)
	}
	li.ExpiryTime = int64(v["expiry_time"].(uint64))
	if c, ok := v["confirmations"].(uint64); ok {
		li.Confirmations = c
	}
	li.Recommended = v["recommended_confirmations"].(uint64)
	if sec, ok := v["secret"].(string); ok {
		if b, err := hex.DecodeString(sec); err == nil && len(b) == 32 {
			copy(li.Secret[:], b)
			li.HasSecret = true
		}
	}
	return li, true
}

func (a SwapVyrion) Lock(id string) (swap.LockInfo, bool) {
	h, err := blockchain.ParseHash(id)
	if err != nil {
		return swap.LockInfo{}, false
	}
	return a.info(h)
}

// FindLock finds the lock to claim with hash (in a block, or pending).
func (a SwapVyrion) FindLock(claim string, hash [32]byte) (swap.LockInfo, bool) {
	ch, err := blockchain.DecodeAddress(claim, a.S.P.AddrVersion)
	if err != nil {
		return swap.LockInfo{}, false
	}
	var best swap.LockInfo
	found := false
	for _, id := range a.S.Chain.LocksFor(map[blockchain.AddrHash]bool{ch: true}) {
		l, ok, _, _ := a.S.Chain.Lock(id)
		if !ok || l.Hash != hash || l.Claim != ch {
			continue
		}
		if li, ok := a.info(id); ok && (!found || li.Status == "active" || li.Status == "claimed") {
			best, found = li, true
		}
	}
	if found {
		return best, true
	}
	for _, t := range a.S.Mempool.All() {
		if t.Kind == blockchain.TxLock && t.Lock.Op == blockchain.LockCreate && t.To == ch && t.Lock.Hash == hash {
			return swap.LockInfo{ID: t.ID().String(), Status: "pending", Amount: t.Amount, Claim: claim, Hash: hash, ExpiryTime: int64(t.Lock.ExpiryTime)}, true
		}
	}
	return swap.LockInfo{}, false
}

func (a SwapVyrion) Claim(id string, secret [32]byte) (string, error) {
	// The engine has its own deadline rules (claims at least an hour before
	// expiry on real networks); scaled-down regtest tests need force.
	r, err := a.S.spendLock(a.w(), params(id, hex.EncodeToString(secret[:]), a.S.P.Name == "regtest"), blockchain.LockClaim)
	if err != nil {
		return "", err
	}
	return r.(map[string]any)["txid"].(string), nil
}

func (a SwapVyrion) Refund(id string) (string, error) {
	r, err := a.S.spendLock(a.w(), params(id), blockchain.LockRefund)
	if err != nil {
		return "", err
	}
	return r.(map[string]any)["txid"].(string), nil
}

// DogeBackendFor picks the Dogecoin data service from the setting dogeapi:
// "" or "blockcypher" (mainnet default), or a Blockbook server URL.
func DogeBackendFor(network, api, token string) (doge.Backend, *doge.Net, error) {
	n := doge.Mainnet
	if network != "main" {
		n = doge.Testnet
	}
	api = strings.TrimSpace(api)
	switch {
	case api == "" || api == "blockcypher":
		if network != "main" {
			return nil, n, nil // no default service for Dogecoin testnet: set dogeapi
		}
		return doge.NewBlockCypher(token), n, nil
	case strings.HasPrefix(api, "http://") || strings.HasPrefix(api, "https://"):
		return &doge.Blockbook{Base: strings.TrimRight(strings.TrimPrefix(strings.TrimPrefix(api, "blockbook:"), ""), "/")}, n, nil
	case strings.HasPrefix(api, "blockbook:"):
		return &doge.Blockbook{Base: strings.TrimRight(strings.TrimPrefix(api, "blockbook:"), "/")}, n, nil
	}
	return nil, n, fmt.Errorf("dogeapi: use blockcypher or a Blockbook server URL (https://...)")
}

// ---- views and RPCs -----------------------------------------------------------

var swapStages = []string{"Agree", "Maker locks", "Taker locks", "Claims", "Done"}

func (s *Service) swapView(sw *swap.Swap) map[string]any {
	a := SwapVyrion{s}
	maker := sw.Role == "maker"
	youGive, youGet := "VYRN", "DOGE"
	giveAmt, getAmt := a.Format(sw.Vyrn), doge.Format(sw.Doge)
	if (sw.Dir == swap.DirSellVyrn) != maker {
		youGive, youGet = "DOGE", "VYRN"
		giveAmt, getAmt = getAmt, giveAmt
	}
	stage := 0
	refund := false
	switch sw.State {
	case "offered":
		stage = 0
	case "init_lock", "wait_init":
		stage = 1
	case "wait_resp", "resp_lock":
		stage = 2
	case "claim", "claimed", "wait_secret", "claim_init":
		stage = 3
	case "wait_refund", "refunding":
		stage, refund = 3, true
	case "done":
		stage = 4
	}
	status := ""
	if n := len(sw.Events); n > 0 {
		status = sw.Events[n-1].Msg
	}
	price := float64(sw.Doge) / float64(doge.Coin) / (float64(sw.Vyrn) / float64(blockchain.Coin))
	v := map[string]any{"id": sw.ID, "role": sw.Role, "direction": sw.Dir, "state": sw.State, "outcome": sw.Outcome,
		"you_give": giveAmt + " " + youGive, "you_get": getAmt + " " + youGet, "give_coin": youGive, "get_coin": youGet,
		"vyrn": a.Format(sw.Vyrn), "doge": doge.Format(sw.Doge), "price_doge_per_vyrn": price,
		"stage": stage, "stages": swapStages, "refunding": refund, "status": status, "last_error": sw.LastError,
		"created": sw.Created, "offer_expires": sw.Expires, "events": sw.Events, "done": sw.State == "done",
		"maker_vyrn": sw.MakerV, "maker_doge": sw.MakerD, "taker_vyrn": sw.TakerV, "taker_doge": sw.TakerD,
		"vyrn_lock": sw.VLockID, "vyrn_other_lock": sw.VOtherID, "doge_fund_tx": sw.FundTx, "doge_spend_tx": sw.SpendTx}
	if s.Swaps == nil {
	} else if ml, tl, tb := s.Swaps.Deadlines(sw); ml > 0 {
		v["maker_lock_expires"], v["taker_lock_expires"], v["taker_locks_by"] = ml, tl, tb
	}
	if sw.OfferCode != "" && sw.State == "offered" {
		v["offer_code"] = sw.OfferCode
	}
	if sw.AcceptCode != "" && !maker && sw.State == "wait_init" {
		v["accept_code"] = sw.AcceptCode
	}
	if s.Swaps != nil {
		if addr, script := s.Swaps.Contract(sw); addr != "" {
			v["doge_contract"], v["doge_contract_script"] = addr, script
		}
	}
	return v
}

func (s *Service) swapReady(W func() *wallet.Wallet) error {
	if s.Swaps == nil || s.SwapDoge == nil {
		return errors.New("atomic swaps are not available in this node")
	}
	if W() != s.Wallet {
		return errors.New("swaps run in the main wallet: switch to it")
	}
	if s.SwapDoge.Backend == nil {
		return errors.New("no Dogecoin data service is set for this network (setting dogeapi)")
	}
	if !s.P.LockActiveAt(s.Chain.Height() + 1) {
		return fmt.Errorf("swaps start with hash locks at block %d", s.P.LockHeight)
	}
	return nil
}

func (s *Service) walletSwapMethods(add func(name, help string, fn func(p []json.RawMessage) (any, error)), W func() *wallet.Wallet) {
	str := func(p []json.RawMessage, i int, what string) (string, error) {
		if i < len(p) {
			raw := strings.TrimSpace(string(p[i]))
			if len(raw) > 0 && (raw[0] == '-' || raw[0] >= '0' && raw[0] <= '9') { // a number (amounts)
				return raw, nil
			}
		}
		v, err := rpc.String(p, i, "", true)
		if err != nil {
			return "", rpc.ParamError{Msg: what + " required"}
		}
		return v, nil
	}
	add("dogeinfo", "dogeinfo\nThis wallet's Dogecoin (for atomic swaps): address, confirmed and pending balance. The key comes from the wallet seed, so the wallet backup covers it.", func(p []json.RawMessage) (any, error) {
		if err := s.swapReady(W); err != nil {
			return nil, err
		}
		addr, c, pend, err := s.Swaps.DogeInfo()
		out := map[string]any{"address": addr, "balance": doge.Format(c), "pending": doge.Format(pend), "service": s.SwapDoge.Backend.Name()}
		if err != nil {
			out["error"] = err.Error()
		}
		return out, nil
	})
	add("dogesend", "dogesend \"doge_address\" amount\nSend DOGE from this wallet's Dogecoin balance (the network fee is added, about 0.2 DOGE).", func(p []json.RawMessage) (any, error) {
		if err := s.swapReady(W); err != nil {
			return nil, err
		}
		to, err := str(p, 0, "Dogecoin address")
		if err != nil {
			return nil, err
		}
		amt, err := str(p, 1, "amount")
		if err != nil {
			return nil, err
		}
		k, err := doge.ParseAmount(strings.TrimSpace(amt))
		if err != nil {
			return nil, rpc.ParamError{Msg: "amount: " + err.Error()}
		}
		id, fee, err := s.Swaps.SendDoge(strings.TrimSpace(to), k)
		if err != nil {
			return nil, err
		}
		return map[string]any{"txid": id, "fee": doge.Format(fee)}, nil
	})
	add("swapoffer", "swapoffer \"sell_vyrn|sell_doge\" vyrn_amount doge_amount\nMake an atomic swap offer: sell_vyrn gives VYRN for DOGE, sell_doge gives DOGE for VYRN. Returns an offer code to send to the other person (valid 1 hour).", func(p []json.RawMessage) (any, error) {
		if err := s.swapReady(W); err != nil {
			return nil, err
		}
		d, err := str(p, 0, "direction")
		if err != nil {
			return nil, err
		}
		dir := map[string]string{"sell_vyrn": swap.DirSellVyrn, "sell_doge": swap.DirSellDoge}[strings.TrimSpace(d)]
		if dir == "" {
			return nil, rpc.ParamError{Msg: "direction is sell_vyrn or sell_doge"}
		}
		v, err := amountParam(p, 1)
		if err != nil {
			return nil, err
		}
		dstr, err := str(p, 2, "DOGE amount")
		if err != nil {
			return nil, err
		}
		dg, err := doge.ParseAmount(strings.TrimSpace(dstr))
		if err != nil {
			return nil, rpc.ParamError{Msg: "DOGE amount: " + err.Error()}
		}
		sw, err := s.Swaps.NewOffer(dir, v, dg)
		if err != nil {
			return nil, err
		}
		return s.swapView(sw), nil
	})
	add("swappreview", "swappreview \"offer_code\"\nShow what an offer code means before accepting it.", func(p []json.RawMessage) (any, error) {
		if err := s.swapReady(W); err != nil {
			return nil, err
		}
		c, err := str(p, 0, "offer code")
		if err != nil {
			return nil, err
		}
		sw, err := s.Swaps.Preview(c)
		if err != nil {
			return nil, err
		}
		v := s.swapView(sw)
		v["doge_confirmations"] = swap.DogeConfirmations(sw.Doge)
		v["vyrn_confirmations"] = RecommendedConfirmations(sw.Vyrn)
		return v, nil
	})
	add("swapaccept", "swapaccept \"offer_code\"\nAccept an offer. Returns an accept code to send back to the person who made the offer; the swap then runs by itself.", func(p []json.RawMessage) (any, error) {
		if err := s.swapReady(W); err != nil {
			return nil, err
		}
		c, err := str(p, 0, "offer code")
		if err != nil {
			return nil, err
		}
		sw, err := s.Swaps.Accept(c)
		if err != nil {
			return nil, err
		}
		return s.swapView(sw), nil
	})
	add("swapstart", "swapstart \"accept_code\"\nThe maker pastes the taker's accept code: the swap starts (your coins are locked now).", func(p []json.RawMessage) (any, error) {
		if err := s.swapReady(W); err != nil {
			return nil, err
		}
		c, err := str(p, 0, "accept code")
		if err != nil {
			return nil, err
		}
		sw, err := s.Swaps.Start(c)
		if err != nil {
			return nil, err
		}
		return s.swapView(sw), nil
	})
	add("swaplist", "swaplist\nThis wallet's atomic swaps, newest first.", func(p []json.RawMessage) (any, error) {
		if s.Swaps == nil {
			return []any{}, nil
		}
		out := []map[string]any{}
		for _, sw := range s.Swaps.List() {
			out = append(out, s.swapView(sw))
		}
		sort.SliceStable(out, func(i, j int) bool { return !out[i]["done"].(bool) && out[j]["done"].(bool) })
		return out, nil
	})
	add("swapget", "swapget \"id\"\nOne swap with its full history.", func(p []json.RawMessage) (any, error) {
		if s.Swaps == nil {
			return nil, errors.New("no swaps")
		}
		id, err := str(p, 0, "swap id")
		if err != nil {
			return nil, err
		}
		sw, ok := s.Swaps.Get(id)
		if !ok {
			return nil, errors.New("no such swap")
		}
		return s.swapView(sw), nil
	})
	add("swapcancel", "swapcancel \"id\"\nCancel a swap before this wallet has locked anything.", func(p []json.RawMessage) (any, error) {
		if s.Swaps == nil {
			return nil, errors.New("no swaps")
		}
		id, err := str(p, 0, "swap id")
		if err != nil {
			return nil, err
		}
		if err := s.Swaps.Cancel(id); err != nil {
			return nil, err
		}
		return map[string]any{"cancelled": id, "time": time.Now().Unix()}, nil
	})
}
