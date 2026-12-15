// Package reports submits validator reports to the settlement layer (the
// `mining` canister). Until the node speaks the IC protocol natively, the dfx
// submitter shells out to `dfx canister call`.
package reports

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

// Units is verified work credited to one miner (by its registered principal).
type Units struct {
	Principal string `json:"principal"`
	NodeID    string `json:"node_id"`
	Units     uint64 `json:"units"`
}

type Report struct {
	Epoch  int64    `json:"epoch"`
	Units  []Units  `json:"units"`
	Failed []string `json:"failed"` // principals of miners that failed spot-checks
	Unix   int64    `json:"unix"`
}

type Submitter interface {
	Submit(ctx context.Context, r Report) error
	Name() string
}

// ---- file: writes reports to disk (offline testing, audit trail) ----

type File struct{ Dir string }

func (f File) Name() string { return "file" }

func (f File) Submit(_ context.Context, r Report) error {
	if err := os.MkdirAll(f.Dir, 0o700); err != nil {
		return err
	}
	b, _ := json.MarshalIndent(r, "", "  ")
	return os.WriteFile(filepath.Join(f.Dir, fmt.Sprintf("report-epoch-%d.json", r.Epoch)), b, 0o600)
}

// ---- none ----

type None struct{}

func (None) Name() string                         { return "none" }
func (None) Submit(context.Context, Report) error { return nil }

// ---- dfx ----

type Dfx struct {
	Canister string
	Network  string
	Identity string
	Binary   string // default "dfx"
}

func (d Dfx) Name() string { return "dfx" }

var principalRe = regexp.MustCompile(`^[a-z0-9]{5}(-[a-z0-9]{3,5})+$`)

// CandidArg renders submit_report's arguments. Principals are validated so a
// malicious peer can't inject Candid through its advertised principal.
func CandidArg(r Report) (string, error) {
	units := append([]Units(nil), r.Units...)
	sort.Slice(units, func(a, b int) bool { return units[a].Principal < units[b].Principal })
	var b strings.Builder
	fmt.Fprintf(&b, "(%d : nat64, vec {", r.Epoch)
	for i, u := range units {
		if !principalRe.MatchString(u.Principal) {
			return "", fmt.Errorf("invalid principal %q", u.Principal)
		}
		if i > 0 {
			b.WriteString(";")
		}
		fmt.Fprintf(&b, " record { principal \"%s\"; %d : nat64 }", u.Principal, u.Units)
	}
	b.WriteString(" }, vec {")
	for i, p := range r.Failed {
		if !principalRe.MatchString(p) {
			return "", fmt.Errorf("invalid principal %q", p)
		}
		if i > 0 {
			b.WriteString(";")
		}
		fmt.Fprintf(&b, " principal \"%s\"", p)
	}
	b.WriteString(" })")
	return b.String(), nil
}

func (d Dfx) Submit(ctx context.Context, r Report) error {
	arg, err := CandidArg(r)
	if err != nil {
		return err
	}
	bin := d.Binary
	if bin == "" {
		bin = "dfx"
	}
	args := []string{"canister", "--network", d.Network}
	if d.Identity != "" {
		args = append([]string{"--identity", d.Identity}, args...)
	}
	args = append(args, "call", d.Canister, "submit_report", arg)
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	out, err := exec.CommandContext(ctx, bin, args...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("dfx submit_report: %v: %s", err, strings.TrimSpace(string(out)))
	}
	if strings.Contains(string(out), "Err") {
		return fmt.Errorf("mining canister rejected report: %s", strings.TrimSpace(string(out)))
	}
	return nil
}

func New(kind string, dataDir string, canister, network, identity string) Submitter {
	switch kind {
	case "dfx":
		return Dfx{Canister: canister, Network: network, Identity: identity}
	case "none":
		return None{}
	default:
		return File{Dir: filepath.Join(dataDir, "reports")}
	}
}
