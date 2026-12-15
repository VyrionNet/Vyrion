package inference

import (
	"context"
	"strings"
	"testing"
)

func TestFallbackWhenModelServerDown(t *testing.T) {
	f := Fallback{Primary: NewLlamaCpp("http://127.0.0.1:1", "m")}
	out, err := f.Chat(context.Background(), []ChatMsg{{Role: "user", Content: "hello agent"}}, 50)
	if err != nil || !strings.Contains(out, "No AI model is running") || !strings.Contains(out, "hello agent") {
		t.Fatalf("got %q, %v", out, err)
	}
}
