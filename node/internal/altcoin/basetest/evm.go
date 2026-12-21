// Package basetest is a small simulated Base network for tests and
// contrib/fakebase: a minimal EVM interpreter (enough of the Cancun
// instruction set to run solc 0.8 output), accounts, blocks, EIP-1559
// transactions and the JSON-RPC subset the wallet uses. It runs the real
// compiled VyrionHTLC bytecode (contracts/), so the wallet is tested
// against the contract it will use. Gas is only roughly accounted.
//
// It is not an Ethereum client: no gas schedule beyond rough costs, no
// precompiles but ecrecover, SHA-256 and identity, no DELEGATECALL or
// SELFDESTRUCT. CREATE and CREATE2 work (for smart-wallet factories).
package basetest

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"math/big"

	"github.com/vyrion-network/vyrion-node/internal/altcoin"
)

var (
	tt256   = new(big.Int).Lsh(big.NewInt(1), 256)
	tt255   = new(big.Int).Lsh(big.NewInt(1), 255)
	mask256 = new(big.Int).Sub(tt256, big.NewInt(1))
)

type Addr = altcoin.EVMAddress

type account struct {
	nonce   uint64
	balance *big.Int
	code    []byte
	storage map[[32]byte][32]byte
}

func (a *account) clone() *account {
	c := &account{nonce: a.nonce, balance: new(big.Int).Set(a.balance), code: a.code, storage: make(map[[32]byte][32]byte, len(a.storage))}
	for k, v := range a.storage {
		c.storage[k] = v
	}
	return c
}

// state is the world state; snapshots are full copies (the test worlds
// are tiny).
type state map[Addr]*account

func (s state) clone() state {
	c := make(state, len(s))
	for k, v := range s {
		c[k] = v.clone()
	}
	return c
}

func (s state) get(a Addr) *account {
	acc := s[a]
	if acc == nil {
		acc = &account{balance: new(big.Int), storage: map[[32]byte][32]byte{}}
		s[a] = acc
	}
	return acc
}

// Log is an emitted event.
type Log struct {
	Address Addr
	Topics  [][32]byte
	Data    []byte
}

// env is the block and transaction context.
type env struct {
	origin  Addr
	number  uint64
	time    uint64
	baseFee *big.Int
	chainID uint64
}

type vm struct {
	st    state
	env   env
	logs  []Log
	depth int
	steps int
}

var errRevert = errors.New("execution reverted")

// call runs code at `to` (or a plain transfer). It returns the output and
// whether it succeeded; on failure the state is rolled back.
func (v *vm) call(caller, to Addr, value *big.Int, input []byte, gas uint64, static bool) ([]byte, bool, uint64) {
	if v.depth > 64 {
		return nil, false, gas
	}
	snap, nlogs := v.st.clone(), len(v.logs)
	fail := func() ([]byte, bool, uint64) { v.st, v.logs = snap, v.logs[:nlogs]; return nil, false, 0 }
	if value.Sign() > 0 {
		if static {
			return fail()
		}
		from := v.st.get(caller)
		if from.balance.Cmp(value) < 0 {
			return fail()
		}
		from.balance.Sub(from.balance, value)
		dst := v.st.get(to)
		dst.balance.Add(dst.balance, value)
	}
	// precompiles
	switch to {
	case Addr{19: 2}:
		h := sha256.Sum256(input)
		return h[:], true, gas - 60
	case Addr{19: 4}:
		return append([]byte(nil), input...), true, gas - 15
	case Addr{19: 1}: // ecrecover(hash, v, r, s)
		in := make([]byte, 128)
		copy(in, input)
		v := new(big.Int).SetBytes(in[32:64])
		if !v.IsUint64() || (v.Uint64() != 27 && v.Uint64() != 28) {
			return nil, true, gas - 3000
		}
		var h [32]byte
		copy(h[:], in[:32])
		sig := append(append(append([]byte(nil), in[64:96]...), in[96:128]...), byte(v.Uint64()))
		a, err := altcoin.RecoverEVMSigner(h, sig)
		if err != nil {
			return nil, true, gas - 3000
		}
		out := make([]byte, 32)
		copy(out[12:], a[:])
		return out, true, gas - 3000
	}
	code := v.st.get(to).code
	if len(code) == 0 {
		return nil, true, gas
	}
	v.depth++
	f := &frame{vm: v, code: code, addr: to, caller: caller, value: value, input: input, gas: gas, static: static}
	out, err := f.run()
	v.depth--
	if err != nil {
		if errors.Is(err, errRevert) {
			v.st, v.logs = snap, v.logs[:nlogs]
			return out, false, f.gas
		}
		v.st, v.logs = snap, v.logs[:nlogs]
		return nil, false, 0
	}
	return out, true, f.gas
}

type frame struct {
	vm      *vm
	code    []byte
	addr    Addr
	caller  Addr
	value   *big.Int
	input   []byte
	gas     uint64
	static  bool
	stack   []*big.Int
	mem     []byte
	retData []byte
}

func (f *frame) push(x *big.Int) {
	if len(f.stack) >= 1024 {
		panic(errors.New("stack overflow"))
	}
	f.stack = append(f.stack, x)
}

func (f *frame) pop() *big.Int {
	if len(f.stack) == 0 {
		panic(errStackUnderflow)
	}
	x := f.stack[len(f.stack)-1]
	f.stack = f.stack[:len(f.stack)-1]
	return x
}

var errStackUnderflow = errors.New("stack underflow")

func (f *frame) use(g uint64) {
	if f.gas < g {
		panic(errors.New("out of gas"))
	}
	f.gas -= g
}

func (f *frame) memExpand(off, size *big.Int) (int, int) {
	if size.Sign() == 0 {
		return 0, 0
	}
	if !off.IsUint64() || !size.IsUint64() || off.Uint64() > 1<<24 || size.Uint64() > 1<<24 {
		panic(errors.New("memory too large"))
	}
	o, s := int(off.Uint64()), int(size.Uint64())
	if need := (o + s + 31) / 32 * 32; need > len(f.mem) {
		f.use(uint64(need-len(f.mem)) / 32 * 3)
		f.mem = append(f.mem, make([]byte, need-len(f.mem))...)
	}
	return o, s
}

func u256(x *big.Int) *big.Int { return x.And(x, mask256) }

func toSigned(x *big.Int) *big.Int {
	if x.Cmp(tt255) >= 0 {
		return new(big.Int).Sub(x, tt256)
	}
	return new(big.Int).Set(x)
}

func fromSigned(x *big.Int) *big.Int {
	if x.Sign() < 0 {
		return new(big.Int).Add(x, tt256)
	}
	return x
}

func word(x *big.Int) [32]byte {
	var w [32]byte
	x.FillBytes(w[:])
	return w
}

func bool2(b bool) *big.Int {
	if b {
		return big.NewInt(1)
	}
	return new(big.Int)
}

func addrOf(x *big.Int) Addr {
	w := word(x)
	return Addr(w[12:])
}

func addrWord(a Addr) *big.Int { return new(big.Int).SetBytes(a[:]) }

func jumpdests(code []byte) map[int]bool {
	d := map[int]bool{}
	for i := 0; i < len(code); i++ {
		op := code[i]
		if op == 0x5b {
			d[i] = true
		} else if op >= 0x60 && op <= 0x7f {
			i += int(op - 0x5f)
		}
	}
	return d
}

func (f *frame) run() (out []byte, err error) {
	defer func() {
		if r := recover(); r != nil {
			if e, ok := r.(error); ok {
				err = e
				return
			}
			panic(r)
		}
	}()
	dests := jumpdests(f.code)
	v := f.vm
	pc := 0
	for {
		v.steps++
		if v.steps > 10_000_000 {
			return nil, errors.New("too many steps")
		}
		if pc >= len(f.code) {
			return nil, nil // STOP
		}
		op := f.code[pc]
		f.use(3)
		switch {
		case op >= 0x60 && op <= 0x7f: // PUSH1..32
			n := int(op - 0x5f)
			b := make([]byte, n)
			copy(b, f.code[min(pc+1, len(f.code)):min(pc+1+n, len(f.code))])
			f.push(new(big.Int).SetBytes(b))
			pc += n + 1
			continue
		case op >= 0x80 && op <= 0x8f: // DUP1..16
			n := int(op - 0x7f)
			if len(f.stack) < n {
				return nil, errStackUnderflow
			}
			f.push(new(big.Int).Set(f.stack[len(f.stack)-n]))
			pc++
			continue
		case op >= 0x90 && op <= 0x9f: // SWAP1..16
			n := int(op - 0x8f)
			if len(f.stack) < n+1 {
				return nil, errStackUnderflow
			}
			t := len(f.stack) - 1
			f.stack[t], f.stack[t-n] = f.stack[t-n], f.stack[t]
			pc++
			continue
		case op >= 0xa0 && op <= 0xa4: // LOG0..4
			if f.static {
				return nil, errors.New("log in a static call")
			}
			o, s := f.memExpand(f.pop(), f.pop())
			n := int(op - 0xa0)
			l := Log{Address: f.addr, Data: append([]byte(nil), f.mem[o:o+s]...)}
			for i := 0; i < n; i++ {
				l.Topics = append(l.Topics, word(f.pop()))
			}
			v.logs = append(v.logs, l)
			f.use(375)
			pc++
			continue
		}
		switch op {
		case 0x00: // STOP
			return nil, nil
		case 0x01:
			a, b := f.pop(), f.pop()
			f.push(u256(a.Add(a, b)))
		case 0x02:
			a, b := f.pop(), f.pop()
			f.push(u256(a.Mul(a, b)))
		case 0x03:
			a, b := f.pop(), f.pop()
			r := new(big.Int).Sub(a, b)
			if r.Sign() < 0 {
				r.Add(r, tt256)
			}
			f.push(r)
		case 0x04:
			a, b := f.pop(), f.pop()
			if b.Sign() == 0 {
				f.push(new(big.Int))
			} else {
				f.push(a.Div(a, b))
			}
		case 0x05: // SDIV
			a, b := toSigned(f.pop()), toSigned(f.pop())
			if b.Sign() == 0 {
				f.push(new(big.Int))
			} else {
				f.push(u256(fromSigned(new(big.Int).Quo(a, b))))
			}
		case 0x06:
			a, b := f.pop(), f.pop()
			if b.Sign() == 0 {
				f.push(new(big.Int))
			} else {
				f.push(a.Mod(a, b))
			}
		case 0x07: // SMOD
			a, b := toSigned(f.pop()), toSigned(f.pop())
			if b.Sign() == 0 {
				f.push(new(big.Int))
			} else {
				f.push(fromSigned(new(big.Int).Rem(a, b)))
			}
		case 0x08, 0x09: // ADDMOD, MULMOD
			a, b, n := f.pop(), f.pop(), f.pop()
			if n.Sign() == 0 {
				f.push(new(big.Int))
			} else if op == 0x08 {
				f.push(a.Add(a, b).Mod(a, n))
			} else {
				f.push(a.Mul(a, b).Mod(a, n))
			}
		case 0x0a: // EXP
			a, b := f.pop(), f.pop()
			f.use(50 * uint64((b.BitLen()+7)/8))
			f.push(new(big.Int).Exp(a, b, tt256))
		case 0x0b: // SIGNEXTEND
			b, x := f.pop(), f.pop()
			if b.Cmp(big.NewInt(31)) < 0 {
				bit := uint(b.Uint64()*8 + 7)
				m := new(big.Int).Sub(new(big.Int).Lsh(big.NewInt(1), bit+1), big.NewInt(1))
				if x.Bit(int(bit)) == 1 {
					x.Or(x, new(big.Int).Xor(mask256, m))
				} else {
					x.And(x, m)
				}
			}
			f.push(x)
		case 0x10:
			a, b := f.pop(), f.pop()
			f.push(bool2(a.Cmp(b) < 0))
		case 0x11:
			a, b := f.pop(), f.pop()
			f.push(bool2(a.Cmp(b) > 0))
		case 0x12:
			a, b := toSigned(f.pop()), toSigned(f.pop())
			f.push(bool2(a.Cmp(b) < 0))
		case 0x13:
			a, b := toSigned(f.pop()), toSigned(f.pop())
			f.push(bool2(a.Cmp(b) > 0))
		case 0x14:
			a, b := f.pop(), f.pop()
			f.push(bool2(a.Cmp(b) == 0))
		case 0x15:
			f.push(bool2(f.pop().Sign() == 0))
		case 0x16:
			a, b := f.pop(), f.pop()
			f.push(a.And(a, b))
		case 0x17:
			a, b := f.pop(), f.pop()
			f.push(a.Or(a, b))
		case 0x18:
			a, b := f.pop(), f.pop()
			f.push(a.Xor(a, b))
		case 0x19:
			a := f.pop()
			f.push(new(big.Int).Xor(a, mask256))
		case 0x1a: // BYTE
			i, x := f.pop(), f.pop()
			if i.Cmp(big.NewInt(32)) >= 0 {
				f.push(new(big.Int))
			} else {
				w := word(x)
				f.push(big.NewInt(int64(w[i.Uint64()])))
			}
		case 0x1b: // SHL
			s, x := f.pop(), f.pop()
			if s.Cmp(big.NewInt(256)) >= 0 {
				f.push(new(big.Int))
			} else {
				f.push(u256(x.Lsh(x, uint(s.Uint64()))))
			}
		case 0x1c: // SHR
			s, x := f.pop(), f.pop()
			if s.Cmp(big.NewInt(256)) >= 0 {
				f.push(new(big.Int))
			} else {
				f.push(x.Rsh(x, uint(s.Uint64())))
			}
		case 0x1d: // SAR
			s, x := f.pop(), toSigned(f.pop())
			n := uint(255)
			if s.Cmp(big.NewInt(256)) < 0 {
				n = uint(s.Uint64())
			}
			f.push(u256(fromSigned(x.Rsh(x, n))))
		case 0x20: // KECCAK256
			o, s := f.memExpand(f.pop(), f.pop())
			h := altcoin.Keccak256(f.mem[o : o+s])
			f.use(30 + 6*uint64((s+31)/32))
			f.push(new(big.Int).SetBytes(h[:]))
		case 0x30:
			f.push(addrWord(f.addr))
		case 0x31: // BALANCE
			f.push(new(big.Int).Set(v.st.get(addrOf(f.pop())).balance))
		case 0x32:
			f.push(addrWord(v.env.origin))
		case 0x33:
			f.push(addrWord(f.caller))
		case 0x34:
			f.push(new(big.Int).Set(f.value))
		case 0x35: // CALLDATALOAD
			i := f.pop()
			var w [32]byte
			if i.IsUint64() && i.Uint64() < uint64(len(f.input)) {
				copy(w[:], f.input[i.Uint64():])
			}
			f.push(new(big.Int).SetBytes(w[:]))
		case 0x36:
			f.push(big.NewInt(int64(len(f.input))))
		case 0x37, 0x39, 0x3e: // CALLDATACOPY, CODECOPY, RETURNDATACOPY
			mo, so, sz := f.pop(), f.pop(), f.pop()
			o, s := f.memExpand(mo, sz)
			src := f.input
			if op == 0x39 {
				src = f.code
			} else if op == 0x3e {
				src = f.retData
				if !so.IsUint64() || so.Uint64()+uint64(s) > uint64(len(src)) {
					return nil, errors.New("return data out of bounds")
				}
			}
			for i := 0; i < s; i++ {
				var b byte
				if so.IsUint64() && so.Uint64()+uint64(i) < uint64(len(src)) {
					b = src[so.Uint64()+uint64(i)]
				}
				f.mem[o+i] = b
			}
		case 0x38:
			f.push(big.NewInt(int64(len(f.code))))
		case 0x3a: // GASPRICE
			f.push(new(big.Int).Set(v.env.baseFee))
		case 0x3b: // EXTCODESIZE
			f.push(big.NewInt(int64(len(v.st.get(addrOf(f.pop())).code))))
		case 0x3d:
			f.push(big.NewInt(int64(len(f.retData))))
		case 0x3f: // EXTCODEHASH
			a := v.st.get(addrOf(f.pop()))
			if len(a.code) == 0 && a.nonce == 0 && a.balance.Sign() == 0 {
				f.push(new(big.Int))
			} else {
				h := altcoin.Keccak256(a.code)
				f.push(new(big.Int).SetBytes(h[:]))
			}
		case 0x40: // BLOCKHASH
			f.pop()
			f.push(new(big.Int))
		case 0x41: // COINBASE
			f.push(new(big.Int))
		case 0x42:
			f.push(new(big.Int).SetUint64(v.env.time))
		case 0x43:
			f.push(new(big.Int).SetUint64(v.env.number))
		case 0x44: // PREVRANDAO
			f.push(big.NewInt(1))
		case 0x45: // GASLIMIT
			f.push(big.NewInt(30_000_000))
		case 0x46:
			f.push(new(big.Int).SetUint64(v.env.chainID))
		case 0x47: // SELFBALANCE
			f.push(new(big.Int).Set(v.st.get(f.addr).balance))
		case 0x48:
			f.push(new(big.Int).Set(v.env.baseFee))
		case 0x50:
			f.pop()
		case 0x51: // MLOAD
			o, _ := f.memExpand(f.pop(), big.NewInt(32))
			f.push(new(big.Int).SetBytes(f.mem[o : o+32]))
		case 0x52: // MSTORE
			off, val := f.pop(), f.pop()
			o, _ := f.memExpand(off, big.NewInt(32))
			w := word(val)
			copy(f.mem[o:], w[:])
		case 0x53: // MSTORE8
			off, val := f.pop(), f.pop()
			o, _ := f.memExpand(off, big.NewInt(1))
			f.mem[o] = byte(val.Uint64() & 0xff)
		case 0x54: // SLOAD
			k := word(f.pop())
			val := v.st.get(f.addr).storage[k]
			f.use(100)
			f.push(new(big.Int).SetBytes(val[:]))
		case 0x55: // SSTORE
			if f.static {
				return nil, errors.New("store in a static call")
			}
			k, val := word(f.pop()), word(f.pop())
			acc := v.st.get(f.addr)
			if val == ([32]byte{}) {
				delete(acc.storage, k)
			} else {
				if _, ok := acc.storage[k]; !ok {
					f.use(20000)
				} else {
					f.use(2900)
				}
				acc.storage[k] = val
			}
		case 0x56: // JUMP
			d := f.pop()
			if !d.IsUint64() || !dests[int(d.Uint64())] {
				return nil, errors.New("bad jump")
			}
			pc = int(d.Uint64())
			continue
		case 0x57: // JUMPI
			d, c := f.pop(), f.pop()
			if c.Sign() != 0 {
				if !d.IsUint64() || !dests[int(d.Uint64())] {
					return nil, errors.New("bad jump")
				}
				pc = int(d.Uint64())
				continue
			}
		case 0x58:
			f.push(big.NewInt(int64(pc)))
		case 0x59:
			f.push(big.NewInt(int64(len(f.mem))))
		case 0x5a: // GAS
			f.push(new(big.Int).SetUint64(f.gas))
		case 0x5b: // JUMPDEST
		case 0x5f: // PUSH0
			f.push(new(big.Int))
		case 0x5e: // MCOPY
			do, so, sz := f.pop(), f.pop(), f.pop()
			o, s := f.memExpand(do, sz)
			so2, _ := f.memExpand(so, sz)
			copy(f.mem[o:o+s], append([]byte(nil), f.mem[so2:so2+s]...))
		case 0xf1, 0xfa: // CALL, STATICCALL
			g, to := f.pop(), addrOf(f.pop())
			value := new(big.Int)
			if op == 0xf1 {
				value = f.pop()
			}
			io, is := f.pop(), f.pop()
			oo, os := f.pop(), f.pop()
			i, isz := f.memExpand(io, is)
			o, osz := f.memExpand(oo, os)
			if op == 0xf1 && value.Sign() > 0 && f.static {
				return nil, errors.New("value transfer in a static call")
			}
			f.use(100)
			avail := f.gas - f.gas/64
			gg := avail
			if g.IsUint64() && g.Uint64() < avail {
				gg = g.Uint64()
			}
			if value.Sign() > 0 {
				gg += 2300 // stipend
				f.use(9000)
			}
			f.gas -= min(gg, f.gas)
			in := append([]byte(nil), f.mem[i:i+isz]...)
			ret, ok, left := v.call(f.addr, to, value, in, gg, f.static || op == 0xfa)
			f.gas += left
			f.retData = ret
			copy(f.mem[o:o+osz], ret)
			f.push(bool2(ok))
		case 0xf0, 0xf5: // CREATE, CREATE2
			if f.static {
				return nil, errors.New("create in a static call")
			}
			value := f.pop()
			io, is := f.pop(), f.pop()
			i, isz := f.memExpand(io, is)
			init := append([]byte(nil), f.mem[i:i+isz]...)
			me := v.st.get(f.addr)
			var addr Addr
			if op == 0xf0 {
				addr = ContractAddress(f.addr, me.nonce)
			} else {
				salt := f.pop()
				var sb [32]byte
				salt.FillBytes(sb[:])
				ih := altcoin.Keccak256(init)
				h := altcoin.Keccak256(append(append(append([]byte{0xff}, f.addr[:]...), sb[:]...), ih[:]...))
				addr = Addr(h[12:])
			}
			me.nonce++
			f.use(32000)
			gg := f.gas - f.gas/64
			f.gas -= gg
			out, ok, left := v.createNested(f.addr, addr, value, init, gg)
			f.gas += left
			if ok {
				f.retData = nil
				f.push(new(big.Int).SetBytes(addr[:]))
			} else {
				f.retData = out
				f.push(new(big.Int))
			}
		case 0xf3, 0xfd: // RETURN, REVERT
			o, s := f.memExpand(f.pop(), f.pop())
			out := append([]byte(nil), f.mem[o:o+s]...)
			if op == 0xfd {
				return out, errRevert
			}
			return out, nil
		case 0xfe:
			return nil, errors.New("invalid instruction")
		default:
			return nil, fmt.Errorf("unsupported instruction 0x%02x", op)
		}
		pc++
	}
}

// create runs init code for a new contract at addr (top level only).
func (v *vm) create(caller, addr Addr, value *big.Int, init []byte, gas uint64) ([]byte, bool) {
	snap := v.st.clone()
	if value.Sign() > 0 {
		from := v.st.get(caller)
		if from.balance.Cmp(value) < 0 {
			return nil, false
		}
		from.balance.Sub(from.balance, value)
		v.st.get(addr).balance.Add(v.st.get(addr).balance, value)
	}
	f := &frame{vm: v, code: init, addr: addr, caller: caller, value: value, gas: gas}
	out, err := f.run()
	if err != nil {
		v.st = snap
		return out, false
	}
	v.st.get(addr).code = out
	v.st.get(addr).nonce = 1
	return out, true
}

// createNested runs init code from a contract (CREATE / CREATE2): its own
// snapshot, an address that must be unused, code stored on success.
func (v *vm) createNested(caller, addr Addr, value *big.Int, init []byte, gas uint64) ([]byte, bool, uint64) {
	if v.depth > 64 {
		return nil, false, gas
	}
	if acc := v.st.get(addr); len(acc.code) > 0 || acc.nonce > 0 {
		return nil, false, 0
	}
	snap, nlogs := v.st.clone(), len(v.logs)
	if value.Sign() > 0 {
		from := v.st.get(caller)
		if from.balance.Cmp(value) < 0 {
			return nil, false, gas
		}
		from.balance.Sub(from.balance, value)
		v.st.get(addr).balance.Add(v.st.get(addr).balance, value)
	}
	v.depth++
	f := &frame{vm: v, code: init, addr: addr, caller: caller, value: value, gas: gas}
	out, err := f.run()
	v.depth--
	if err != nil {
		v.st, v.logs = snap, v.logs[:nlogs]
		if errors.Is(err, errRevert) {
			return out, false, f.gas
		}
		return nil, false, 0
	}
	acc := v.st.get(addr)
	acc.code, acc.nonce = out, 1
	return nil, true, f.gas
}

// ContractAddress is CREATE's address: keccak(rlp([sender, nonce]))[12:].
func ContractAddress(sender Addr, nonce uint64) Addr {
	var n []byte
	if nonce == 0 {
		n = []byte{0x80}
	} else if nonce < 0x80 {
		n = []byte{byte(nonce)}
	} else {
		b := new(big.Int).SetUint64(nonce).Bytes()
		n = append([]byte{0x80 + byte(len(b))}, b...)
	}
	body := append(append([]byte{0x94}, sender[:]...), n...)
	h := altcoin.Keccak256(append([]byte{0xc0 + byte(len(body))}, body...))
	return Addr(h[12:])
}
