package shard

import (
	"crypto/ed25519"
	"math"
	"math/rand"
	"testing"
)

func TestHiddenEncodings(t *testing.T) {
	x := [][]float32{make([]float32, 64), make([]float32, 64)}
	for i := range x {
		for j := range x[i] {
			x[i][j] = float32(rand.NormFloat64())
		}
	}
	x[1][5] = 300 // an outlier channel
	for _, enc := range []string{EncF16, EncQ8} {
		b := EncodeHidden(x, enc)
		if len(b) > HiddenBytes(enc, 2, 64) {
			t.Fatal("size")
		}
		y, err := DecodeHidden(b, enc, 2, 64)
		if err != nil {
			t.Fatal(err)
		}
		var num, den float64
		for i := range x {
			for j := range x[i] {
				d := float64(x[i][j] - y[i][j])
				num += d * d
				den += float64(x[i][j]) * float64(x[i][j])
			}
		}
		if math.Sqrt(num/den) > 0.01 {
			t.Errorf("%s: relative error %g", enc, math.Sqrt(num/den))
		}
		if _, err := DecodeHidden(b[:len(b)-1], enc, 2, 64); err == nil {
			t.Error("short accepted")
		}
	}
	bad := EncodeHidden([][]float32{make([]float32, 32)}, EncF16)
	bad[0], bad[1] = 0x00, 0x7c // +Inf
	if _, err := DecodeHidden(bad, EncF16, 1, 32); err == nil {
		t.Error("inf accepted")
	}
}

func TestTopK(t *testing.T) {
	l := []float32{1, 5, 3, 9, -2, 7}
	c := TopK(l, 3)
	if len(c) != 3 || c[0].ID != 3 || c[1].ID != 5 || c[2].ID != 1 {
		t.Fatal(c)
	}
	b := EncodeTop([][]Cand{c})
	d, err := DecodeTop(b, 1, 3, 6)
	if err != nil || d[0][0] != c[0] {
		t.Fatal(err)
	}
	if _, err := DecodeTop(b, 1, 3, 3); err == nil {
		t.Fatal("out of vocab accepted")
	}
}

func TestChannel(t *testing.T) {
	cpub, cpriv, _ := ed25519.GenerateKey(nil)
	wpub, wpriv, _ := ed25519.GenerateKey(nil)
	_ = cpub
	ce, ceh := NewEphemeral()
	h := &Hello{From: "x", Eph: ceh, Unix: 1, Model: "m", A: 0, B: 4, MaxCtx: 100}
	SignHello(h, cpriv)
	if _, err := VerifyHello(h); err != nil {
		t.Fatal(err)
	}
	h2 := *h
	h2.B = 5
	if _, err := VerifyHello(&h2); err == nil {
		t.Fatal("tampered hello accepted")
	}
	we, weh := NewEphemeral()
	w := &Welcome{Session: "s1", Eph: weh, Unix: 2, Price: 7}
	w.Sig = hexSig(wpriv, w.Digest(h.Digest()))
	wc, err := WorkerChannel(we, h, w)
	if err != nil {
		t.Fatal(err)
	}
	cc, err := CoordChannel(ce, h, w, wpub)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := CoordChannel(ce, h, w, cpub); err == nil {
		t.Fatal("welcome from the wrong key accepted")
	}
	m1 := cc.Seal([]byte("hello worker"), 0)
	got, seq, err := wc.Open(m1, 0)
	if err != nil || string(got) != "hello worker" || seq != 1 {
		t.Fatal(err, string(got))
	}
	if _, _, err := wc.Open(m1, 0); err == nil {
		t.Fatal("replay accepted")
	}
	r := wc.Seal([]byte("hi"), seq)
	if got, _, err := cc.Open(r, 1); err != nil || string(got) != "hi" {
		t.Fatal(err)
	}
	if _, _, err := cc.Open(r, 2); err == nil {
		t.Fatal("reply for the wrong request accepted")
	}
	m2 := cc.Seal([]byte("x"), 0)
	m2[len(m2)-1] ^= 1
	if _, _, err := wc.Open(m2, 0); err == nil {
		t.Fatal("tampered message accepted")
	}
	// a worker cannot send something that opens as a request on the worker side
	if _, _, err := wc.Open(r, 0); err == nil {
		t.Fatal("reflected message accepted")
	}
}

func hexSig(k ed25519.PrivateKey, d []byte) string {
	const hx = "0123456789abcdef"
	s := ed25519.Sign(k, d)
	out := make([]byte, 0, 128)
	for _, b := range s {
		out = append(out, hx[b>>4], hx[b&15])
	}
	return string(out)
}

func TestHKDFVector(t *testing.T) {
	// RFC 5869 test case 1
	ikm := make([]byte, 22)
	for i := range ikm {
		ikm[i] = 0x0b
	}
	salt := []byte{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12}
	info := []byte{0xf0, 0xf1, 0xf2, 0xf3, 0xf4, 0xf5, 0xf6, 0xf7, 0xf8, 0xf9}
	got := hkdfSHA256(ikm, salt, info, 42)
	want := "3cb25f25faacd57a90434f64d0362f2a2d2d0a90cf1a5a4c5db02d56ecc4c5bf34007208d5b887185865"
	const hx = "0123456789abcdef"
	s := ""
	for _, b := range got {
		s += string([]byte{hx[b>>4], hx[b&15]})
	}
	if s != want {
		t.Fatal(s)
	}
}
