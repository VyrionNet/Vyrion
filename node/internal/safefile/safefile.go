// Package safefile writes small state files (wallet, agents, settings) so a
// crash or power cut can never leave them empty or half-written, and reads
// them back from the newest intact copy.
//
// Write: data goes to <file>.tmp and is flushed to disk; the current file
// becomes <file>.bak; then <file>.tmp is renamed into place. At every
// moment at least one complete copy exists on disk.
package safefile

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// Write replaces path with data durably, keeping the previous version as path.bak.
func Write(path string, data []byte, perm os.FileMode) error {
	tmp := path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, perm)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil { // the bytes are on disk before any rename
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if _, err := os.Stat(path); err == nil {
		if err := os.Rename(path, path+".bak"); err != nil {
			return err
		}
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	syncDir(filepath.Dir(path))
	return nil
}

func syncDir(dir string) {
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync() // not supported on Windows; NTFS journals the rename
		d.Close()
	}
}

// ErrNotExist: no copy of the file exists at all.
var ErrNotExist = errors.New("file does not exist")

// Read returns the newest intact copy: path, then path.tmp (a save that was
// flushed but not yet renamed), then path.bak. valid decides whether a copy is
// intact (e.g. it parses). from is the file actually used.
func Read(path string, valid func([]byte) error) (data []byte, from string, err error) {
	var firstErr error
	seen := false
	for _, p := range []string{path, path + ".tmp", path + ".bak"} {
		b, err := os.ReadFile(p)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		seen = true
		if err == nil {
			err = valid(b)
		}
		if err == nil {
			return b, p, nil
		}
		if firstErr == nil {
			firstErr = fmt.Errorf("%s: %w", p, err)
		}
	}
	if !seen {
		return nil, "", ErrNotExist
	}
	return nil, "", firstErr
}

// Quarantine renames a damaged file (and its .tmp/.bak) out of the way, so
// it is kept for recovery but no longer loaded. Returns the new name.
func Quarantine(path string) string {
	stamp := time.Now().Format("20060102-150405")
	dst := path + ".corrupt-" + stamp
	_ = os.Rename(path, dst)
	for _, ext := range []string{".tmp", ".bak"} {
		if _, err := os.Stat(path + ext); err == nil {
			_ = os.Rename(path+ext, dst+ext)
		}
	}
	return dst
}
