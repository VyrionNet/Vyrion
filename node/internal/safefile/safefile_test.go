package safefile

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func isJSON(b []byte) error { var v any; return json.Unmarshal(b, &v) }

func TestWriteKeepsBackupAndRecovers(t *testing.T) {
	p := filepath.Join(t.TempDir(), "agents.json")
	if _, _, err := Read(p, isJSON); err != ErrNotExist {
		t.Fatalf("missing file: %v", err)
	}
	if err := Write(p, []byte(`{"v":1}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Write(p, []byte(`{"v":2}`), 0o600); err != nil {
		t.Fatal(err)
	}
	// Simulate the crash seen on Windows: the file exists but is all zero bytes.
	os.WriteFile(p, make([]byte, 300), 0o600)
	b, from, err := Read(p, isJSON)
	if err != nil || string(b) != `{"v":1}` || from != p+".bak" {
		t.Fatalf("recovery: %q from %s, %v", b, from, err)
	}
	// A flushed but not yet renamed save wins over the backup.
	os.WriteFile(p+".tmp", []byte(`{"v":3}`), 0o600)
	if b, _, _ := Read(p, isJSON); string(b) != `{"v":3}` {
		t.Fatalf("tmp not used: %q", b)
	}
	// Nothing intact: an error, and Quarantine moves everything aside.
	os.WriteFile(p+".tmp", []byte{0, 0}, 0o600)
	os.WriteFile(p+".bak", []byte{0}, 0o600)
	if _, _, err := Read(p, isJSON); err == nil {
		t.Fatal("corrupt copies accepted")
	}
	q := Quarantine(p)
	if _, err := os.Stat(p); !os.IsNotExist(err) {
		t.Fatal("original still in place")
	}
	if _, err := os.Stat(q); err != nil {
		t.Fatal("quarantined copy missing")
	}
}
