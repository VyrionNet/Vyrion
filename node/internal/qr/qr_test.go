package qr

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"os"
	"testing"
)

// Reference vector: "HELLO WORLD", version 1-M (thonky.com QR tutorial).
func TestReedSolomonVector(t *testing.T) {
	data := []byte{32, 91, 11, 120, 209, 114, 220, 77, 67, 64, 236, 17, 236, 17, 236, 17}
	want := []byte{196, 35, 39, 119, 235, 215, 231, 226, 93, 23}
	if got := ECCodewords(data, 10); !bytes.Equal(got, want) {
		t.Fatalf("RS mismatch:\n got %v\nwant %v", got, want)
	}
}

func TestSizesAndLimits(t *testing.T) {
	for _, n := range []int{1, 14, 60, 90, 150, 213} {
		g, err := Encode(string(bytes.Repeat([]byte("a"), n)))
		if err != nil {
			t.Fatalf("len %d: %v", n, err)
		}
		if (len(g)-17)%4 != 0 {
			t.Fatalf("bad size %d", len(g))
		}
	}
	if _, err := Encode(string(bytes.Repeat([]byte("a"), 214))); err == nil {
		t.Fatal("expected too-long error")
	}
}

// WritePNGs is used by an external decoder check (set QR_PNG_DIR).
func TestWritePNGsForDecoder(t *testing.T) {
	dir := os.Getenv("QR_PNG_DIR")
	if dir == "" {
		t.Skip("set QR_PNG_DIR to write PNGs for decoding")
	}
	samples := []string{
		"hello",
		"k2t6j-2nvnp-4zjm3-25dtz-6xhaa-c7boj-5gayf-oj3xs-i43lp-teztq-6ae",
		"k2t6j-2nvnp-4zjm3-25dtz-6xhaa-c7boj-5gayf-oj3xs-i43lp-teztq-6ae-dfxgiyy.102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f20",
		"vyrion:k2t6j-2nvnp-4zjm3-25dtz-6xhaa-c7boj-5gayf-oj3xs-i43lp-teztq-6ae?amount=12.5&label=Coffee%20shop%20payment%20for%20the%20morning%20team",
		string(bytes.Repeat([]byte("Z"), 200)),
	}
	for i, s := range samples {
		g, err := Encode(s)
		if err != nil {
			t.Fatal(err)
		}
		scale, n := 8, len(g)+8
		img := image.NewGray(image.Rect(0, 0, n*scale, n*scale))
		for y := 0; y < n*scale; y++ {
			for x := 0; x < n*scale; x++ {
				gx, gy := x/scale-4, y/scale-4
				c := color.Gray{255}
				if gx >= 0 && gy >= 0 && gx < len(g) && gy < len(g) && g[gy][gx] {
					c = color.Gray{0}
				}
				img.SetGray(x, y, c)
			}
		}
		f, _ := os.Create(fmt.Sprintf("%s/qr%d.png", dir, i))
		_ = png.Encode(f, img)
		f.Close()
		os.WriteFile(fmt.Sprintf("%s/qr%d.txt", dir, i), []byte(s), 0o644)
	}
}
