package wallet

import (
	"sync"
	"testing"
)

func TestNewLockSecretConcurrentUnique(t *testing.T) {
	w, _, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	seen := map[[32]byte]bool{}
	var wg sync.WaitGroup
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _, h, err := w.NewLockSecret(func([32]byte) bool { return false })
			if err != nil {
				t.Error(err)
				return
			}
			mu.Lock()
			defer mu.Unlock()
			if seen[h] {
				t.Error("one secret handed out twice")
			}
			seen[h] = true
		}()
	}
	wg.Wait()
}
