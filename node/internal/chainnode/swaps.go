package chainnode

// Atomic swaps of VYRN against DOGE, LTC and DASH (internal/swap): the node side. The adapter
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

	"github.com/vyrion-network/vyrion-node/internal/altcoin"
	"github.com/vyrion-network/vyrion-node/internal/blockchain"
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

// DogeBackendFor picks the Dogecoin data service from the setting dogeapi.
func DogeBackendFor(network, api, token string) (altcoin.Backend, *altcoin.Net, error) {
	return BackendFor(altcoin.DOGE, network, api, token)
}

// BackendFor picks coin c's data service from its setting (dogeapi, ltcapi,
// dashapi): "" or "blockcypher" (the mainnet default), or a Blockbook server
// URL. Testnets have no default: nil means not set up.
func BackendFor(c *altcoin.Chain, network, api, token string) (altcoin.Backend, *altcoin.Net, error) {
	n := c.Net(network)
	api = strings.TrimSpace(api)
	switch {
	case strings.HasPrefix(api, "electrum:"): // electrum:host:port,host:port (TLS)
		var servers []string
		for _, h := range strings.Split(strings.TrimPrefix(api, "electrum:"), ",") {
			if h = strings.TrimSpace(h); h != "" {
				servers = append(servers, h)
			}
		}
		if len(servers) == 0 {
			return nil, n, fmt.Errorf("%sapi: electrum:host:port[,host:port...]", strings.ToLower(c.Ticker))
		}
		return &altcoin.Electrum{Servers: servers, Net: n}, n, nil
	case api == "" && c.CypherPath == "" && len(c.Electrum) > 0: // Bitcoin Cash: public Electrum servers
		if network != "main" {
			return nil, n, nil
		}
		return &altcoin.Electrum{Servers: c.Electrum, Net: n}, n, nil
	case api == "" || api == "blockcypher":
		if network != "main" || c.CypherPath == "" {
			return nil, n, nil
		}
		return altcoin.NewBlockCypherFor(c, token), n, nil
	case strings.HasPrefix(api, "http://") || strings.HasPrefix(api, "https://"):
		return &altcoin.Blockbook{Base: strings.TrimRight(api, "/")}, n, nil
	case strings.HasPrefix(api, "blockbook:"):
		return &altcoin.Blockbook{Base: strings.TrimRight(strings.TrimPrefix(api, "blockbook:"), "/")}, n, nil
	}
	return nil, n, fmt.Errorf("%sapi: use blockcypher, electrum:host:port or a Blockbook server URL (https://...)", strings.ToLower(c.Ticker))
}

// XRPLFor picks the XRP Ledger servers from the setting xrpapi: "" (the
// public servers, mainnet only) or a comma-separated list of JSON-RPC URLs.
func XRPLFor(network, api string) (*altcoin.XRPL, *altcoin.Net, error) {
	n := altcoin.XRP.Net(network)
	var servers []string
	for _, u := range strings.Split(api, ",") {
		u = strings.TrimSpace(u)
		if u == "" {
			continue
		}
		if !strings.HasPrefix(u, "https://") && !strings.HasPrefix(u, "http://") {
			return nil, n, errors.New("xrpapi: comma-separated server URLs (https://...)")
		}
		servers = append(servers, u)
	}
	if len(servers) == 0 {
		if network != "main" {
			return nil, n, nil
		}
		servers = altcoin.XRP.RPC
	}
	return &altcoin.XRPL{Servers: servers}, n, nil
}

// HorizonFor picks the Stellar Horizon servers from the setting xlmapi: ""
// (the public servers, mainnet only) or a comma-separated list of URLs.
func HorizonFor(network, api string) (*altcoin.Horizon, *altcoin.Net, error) {
	n := altcoin.XLM.Net(network)
	var servers []string
	for _, u := range strings.Split(api, ",") {
		u = strings.TrimSpace(u)
		if u == "" {
			continue
		}
		if !strings.HasPrefix(u, "https://") && !strings.HasPrefix(u, "http://") {
			return nil, n, errors.New("xlmapi: comma-separated Horizon server URLs (https://...)")
		}
		servers = append(servers, strings.TrimRight(u, "/"))
	}
	if len(servers) == 0 {
		if network != "main" {
			return nil, n, nil
		}
		servers = altcoin.XLM.Horizon
	}
	return &altcoin.Horizon{Servers: servers}, n, nil
}

// BaseFor sets up Base (USDC and ETH) from the settings baseapi (RPC URLs,
// default the public servers), basecontract (the swap contract, default
// the deployed one) and baseusdc (tests only). Both coins share the RPC
// connection, the contract and the address. Without a contract address
// Base swaps are off (nil, nil).
func BaseFor(network, api, contract, usdc string) (usdcConf, ethConf *swap.BaseConf, err error) {
	n := altcoin.ETH.Net(network)
	var servers []string
	for _, u := range strings.Split(api, ",") {
		if u = strings.TrimSpace(u); u == "" {
			continue
		}
		if !strings.HasPrefix(u, "https://") && !strings.HasPrefix(u, "http://") {
			return nil, nil, errors.New("baseapi: comma-separated RPC server URLs (https://...)")
		}
		servers = append(servers, u)
	}
	if len(servers) == 0 {
		servers = n.RPC
	}
	if contract == "" {
		contract = n.HTLC
	}
	if contract == "" {
		return nil, nil, nil
	}
	htlc, err := altcoin.ParseEVMAddress(contract)
	if err != nil {
		return nil, nil, fmt.Errorf("basecontract: %v", err)
	}
	tokenStr := altcoin.USDC.Net(network).Token
	if usdc != "" {
		if network == "main" {
			return nil, nil, errors.New("baseusdc is for test networks only")
		}
		tokenStr = usdc
	}
	token, err := altcoin.ParseEVMAddress(tokenStr)
	if err != nil {
		return nil, nil, fmt.Errorf("baseusdc: %v", err)
	}
	rpc := &altcoin.BaseRPC{Servers: servers}
	nonces := &swap.NonceBook{} // ETH and USDC sign with one key: one nonce sequence
	usdcConf = &swap.BaseConf{RPC: rpc, ChainID: n.ChainID, HTLC: htlc, Token: token, USDC: token, Nonces: nonces}
	ethConf = &swap.BaseConf{RPC: rpc, ChainID: n.ChainID, HTLC: htlc, USDC: token, Nonces: nonces}
	return usdcConf, ethConf, nil
}

// ---- views and RPCs -----------------------------------------------------------

var swapStages = []string{"Agree", "Maker locks", "Taker locks", "Claims", "Done"}

func (s *Service) swapView(sw *swap.Swap) map[string]any {
	a := SwapVyrion{s}
	maker := sw.Role == "maker"
	coin := sw.Ticker()
	chain := altcoin.ChainByTicker(coin)
	if chain == nil {
		chain = altcoin.DOGE
	}
	youGive, youGet := "VYRN", coin
	giveAmt, getAmt := a.Format(sw.Vyrn), altcoin.Format(sw.Doge)
	if (sw.Dir == swap.DirSellVyrn) != maker {
		youGive, youGet = coin, "VYRN"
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
	price := float64(sw.Doge) / float64(altcoin.Coin) / (float64(sw.Vyrn) / float64(blockchain.Coin))
	v := map[string]any{"id": sw.ID, "role": sw.Role, "direction": sw.Dir, "state": sw.State, "outcome": sw.Outcome,
		"you_give": giveAmt + " " + youGive, "you_get": getAmt + " " + youGet, "give_coin": youGive, "get_coin": youGet,
		"coin": coin, "coin_name": chain.Name, "coin_amount": altcoin.Format(sw.Doge), "price_per_vyrn": price, "tx_explorer": chain.TxExplorer,
		"vyrn": a.Format(sw.Vyrn), "doge": altcoin.Format(sw.Doge), "price_doge_per_vyrn": price,
		"stage": stage, "stages": swapStages, "refunding": refund, "status": status, "last_error": sw.LastError,
		"created": sw.Created, "offer_expires": sw.Expires, "events": sw.Events, "done": sw.State == "done",
		"maker_vyrn": sw.MakerV, "maker_doge": sw.MakerD, "taker_vyrn": sw.TakerV, "taker_doge": sw.TakerD,
		"vyrn_lock": sw.VLockID, "vyrn_other_lock": sw.VOtherID, "doge_fund_tx": sw.FundTx, "doge_spend_tx": sw.SpendTx,
		"coin_fund_tx": sw.FundTx, "coin_spend_tx": sw.SpendTx}
	if s.Swaps == nil {
	} else if ml, tl, tb := s.Swaps.Deadlines(sw); ml > 0 {
		v["maker_lock_expires"], v["taker_lock_expires"], v["taker_locks_by"] = ml, tl, tb
	}
	if sw.Board != "" {
		v["board_take"], v["board_offer"], v["board_reported"], v["board_vyrn_sent"] = sw.Board, sw.BoardOffer, sw.BoardSent, sw.BoardDelivered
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
			v["contract"], v["contract_script"] = addr, script
		}
	}
	return v
}

func (s *Service) swapReady(W func() *wallet.Wallet) error {
	if s.Swaps == nil {
		return errors.New("atomic swaps are not available in this node")
	}
	if W() != s.Wallet {
		return errors.New("swaps run in the main wallet: switch to it")
	}
	if len(s.Swaps.Alts()) == 0 {
		return errors.New("no coin data service is set for this network (settings dogeapi, ltcapi, dashapi, bchapi, xrpapi, xlmapi, baseapi)")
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
	coinView := func(a *swap.Alt) map[string]any {
		addr, c, pend, err := s.Swaps.CoinInfo(a)
		ch := a.Chain
		out := map[string]any{"coin": ch.Ticker, "name": ch.Name, "address": addr, "balance": altcoin.Format(c), "pending": altcoin.Format(pend),
			"service": a.Service(), "decimals": coinDecimals(ch), "min_swap": altcoin.Format(ch.MinSwap), "max_swap": altcoin.Format(ch.MaxSwap),
			"fee_reserve": altcoin.Format(ch.FeeReserve), "tx_explorer": ch.TxExplorer}
		if err != nil {
			out["error"] = err.Error()
		}
		return out
	}
	send := func(a *swap.Alt, p []json.RawMessage, i int) (any, error) {
		memo := ""
		if len(p) > i+2 { // XRP destination tag or Stellar memo
			ts, err := str(p, i+2, "destination tag or memo")
			if err != nil {
				return nil, err
			}
			memo = strings.TrimSpace(ts)
		}
		to, err := str(p, i, a.Chain.Name+" address")
		if err != nil {
			return nil, err
		}
		amt, err := str(p, i+1, "amount")
		if err != nil {
			return nil, err
		}
		k, err := altcoin.ParseAmount(strings.TrimSpace(amt))
		if err != nil {
			return nil, rpc.ParamError{Msg: "amount: " + err.Error()}
		}
		id, fee, err := s.Swaps.SendCoinMemo(a, strings.TrimSpace(to), k, memo)
		if err != nil {
			return nil, err
		}
		return map[string]any{"txid": id, "fee": altcoin.Format(fee), "coin": a.Chain.Ticker}, nil
	}
	alt := func(p []json.RawMessage, i int) (*swap.Alt, error) {
		t := ""
		if i < len(p) {
			t, _ = rpc.String(p, i, "", false)
		}
		return s.Swaps.Alt(t)
	}
	add("coininfo", "coininfo ( \"coin\" )\nThis wallet's coins for atomic swaps (DOGE, LTC, DASH, BCH, XRP, XLM): address, confirmed and pending balance (XRP and XLM: what is free above the account reserve or minimum balance), swap limits. Each coin's key comes from the wallet seed, so the wallet backup covers them. Without a coin: all of them.", func(p []json.RawMessage) (any, error) {
		if err := s.swapReady(W); err != nil {
			return nil, err
		}
		if len(p) > 0 {
			a, err := alt(p, 0)
			if err != nil {
				return nil, err
			}
			return coinView(a), nil
		}
		out := []map[string]any{}
		for _, a := range s.Swaps.Alts() {
			out = append(out, coinView(a))
		}
		return out, nil
	})
	add("coinsend", "coinsend \"coin\" \"address\" amount ( destination_tag_or_memo )\nSend DOGE, LTC, DASH, BCH, XRP or XLM from this wallet's balance of that coin (the network fee is added). Litecoin can pay ltc1 addresses, Bitcoin Cash CashAddr or legacy addresses. For XRP, give the destination tag an exchange asks for; for XLM, the memo (a number, or a text of up to 28 bytes).", func(p []json.RawMessage) (any, error) {
		if err := s.swapReady(W); err != nil {
			return nil, err
		}
		a, err := alt(p, 0)
		if err != nil {
			return nil, err
		}
		return send(a, p, 1)
	})
	add("dogeinfo", "dogeinfo\nThis wallet's Dogecoin (for atomic swaps): address, confirmed and pending balance. Same as coininfo DOGE.", func(p []json.RawMessage) (any, error) {
		if err := s.swapReady(W); err != nil {
			return nil, err
		}
		a, err := s.Swaps.Alt("DOGE")
		if err != nil {
			return nil, err
		}
		return coinView(a), nil
	})
	add("dogesend", "dogesend \"doge_address\" amount\nSend DOGE from this wallet's Dogecoin balance (the network fee is added, about 0.2 DOGE). Same as coinsend DOGE.", func(p []json.RawMessage) (any, error) {
		if err := s.swapReady(W); err != nil {
			return nil, err
		}
		a, err := s.Swaps.Alt("DOGE")
		if err != nil {
			return nil, err
		}
		return send(a, p, 0)
	})
	add("swapoffer", "swapoffer \"sell_vyrn|buy_vyrn\" vyrn_amount coin_amount ( \"coin\" )\nMake an atomic swap offer against DOGE (default), LTC, DASH, BCH, XRP or XLM: sell_vyrn gives VYRN for the coin, buy_vyrn gives the coin for VYRN (sell_doge, sell_ltc, sell_dash, sell_bch, sell_xrp and sell_xlm also work). Returns an offer code to send to the other person (valid 1 hour).", func(p []json.RawMessage) (any, error) {
		if err := s.swapReady(W); err != nil {
			return nil, err
		}
		d, err := str(p, 0, "direction")
		if err != nil {
			return nil, err
		}
		d = strings.ToLower(strings.TrimSpace(d))
		coin := ""
		dir := map[string]string{"sell_vyrn": swap.DirSellVyrn, "buy_vyrn": swap.DirSellDoge}[d]
		if dir == "" && strings.HasPrefix(d, "sell_") { // sell_doge, sell_ltc, sell_dash
			if c := altcoin.ChainByTicker(strings.TrimPrefix(d, "sell_")); c != nil {
				dir, coin = swap.DirSellDoge, c.Ticker
			}
		}
		if dir == "" {
			return nil, rpc.ParamError{Msg: "direction is sell_vyrn or buy_vyrn"}
		}
		if len(p) > 3 {
			c, _ := rpc.String(p, 3, "", false)
			if coin != "" && altcoin.ChainByTicker(c) != altcoin.ChainByTicker(coin) {
				return nil, rpc.ParamError{Msg: "the direction and the coin disagree"}
			}
			coin = c
		}
		a, err := s.Swaps.Alt(coin)
		if err != nil {
			return nil, err
		}
		v, err := amountParam(p, 1)
		if err != nil {
			return nil, err
		}
		dstr, err := str(p, 2, a.Chain.Ticker+" amount")
		if err != nil {
			return nil, err
		}
		dg, err := altcoin.ParseAmount(strings.TrimSpace(dstr))
		if err != nil {
			return nil, rpc.ParamError{Msg: a.Chain.Ticker + " amount: " + err.Error()}
		}
		sw, err := s.Swaps.NewOfferCoin(a.Chain.Ticker, dir, v, dg)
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
		if c := altcoin.ChainByTicker(sw.Ticker()); c != nil {
			v["doge_confirmations"] = c.Confirmations(sw.Doge) // 0.22.1 name
			v["coin_confirmations"] = c.Confirmations(sw.Doge)
		}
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
	add("boardpublish", "boardpublish \"USDC|ETH\" price vyrn_min vyrn_max ( max_open hours )\nSell VYRN on the swap offer board (vyrionnet.com/swap): buyers on Base pay USDC or ETH at price (coin per VYRN), each taking from vyrn_min up to what is left of vyrn_max, at most max_open (default 3) at once, for hours (default 72). Keep this wallet running and unlocked: it checks each buyer, locks the VYRN for them, claims their payment and sends them the VYRN, all by itself.", func(p []json.RawMessage) (any, error) {
		if err := s.swapReady(W); err != nil {
			return nil, err
		}
		var args [4]string
		names := []string{"coin", "price", "vyrn_min", "vyrn_max"}
		for i := range args {
			v, err := str(p, i, names[i])
			if err != nil {
				return nil, err
			}
			args[i] = strings.TrimSpace(v)
		}
		maxOpen, hours := 3, 72
		if len(p) > 4 {
			n, err := rpc.Int(p, 4, 3)
			if err != nil || n < 1 || n > 20 {
				return nil, rpc.ParamError{Msg: "max_open is 1 to 20"}
			}
			maxOpen = int(n)
		}
		if len(p) > 5 {
			n, err := rpc.Int(p, 5, 72)
			if err != nil || n < 1 || n > 24*30 {
				return nil, rpc.ParamError{Msg: "hours is 1 to 720"}
			}
			hours = int(n)
		}
		pub, err := s.Swaps.PublishOffer(args[0], args[1], args[2], args[3], maxOpen, hours)
		if err != nil {
			return nil, err
		}
		return boardOfferView(*pub), nil
	})
	add("boardoffers", "boardoffers\nThis wallet's offers on the swap offer board.", func(p []json.RawMessage) (any, error) {
		if s.Swaps == nil {
			return []any{}, nil
		}
		out := []map[string]any{}
		for _, pub := range s.Swaps.PublishedOffers() {
			out = append(out, boardOfferView(pub))
		}
		return out, nil
	})
	add("boardwithdraw", "boardwithdraw \"offer_id\"\nTake an offer off the swap offer board (purchases already started carry on).", func(p []json.RawMessage) (any, error) {
		if err := s.swapReady(W); err != nil {
			return nil, err
		}
		id, err := str(p, 0, "offer id")
		if err != nil {
			return nil, err
		}
		if err := s.Swaps.WithdrawOffer(strings.TrimSpace(id)); err != nil {
			return nil, err
		}
		return map[string]any{"withdrawn": id}, nil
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

func coinDecimals(c *altcoin.Chain) int {
	if c.Decimals == 0 {
		return 8
	}
	return c.Decimals
}

func boardOfferView(p swap.Published) map[string]any {
	o := p.Offer
	return map[string]any{"id": p.ID, "coin": o.Coin, "price": o.Price, "vyrn_min": o.VyrnMin, "vyrn_max": o.VyrnMax, "max_open": o.MaxOpen,
		"maker_vyrn": o.MakerV, "maker_base": o.MakerBase, "expires": o.Expires, "created": p.Created, "withdrawn": p.Withdrawn,
		"open": !p.Withdrawn && o.Expires > time.Now().Unix()}
}
