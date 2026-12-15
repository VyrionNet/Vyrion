// vyrion-release: sign Vyrion releases so nodes can update themselves safely.
//
//	vyrion-release keygen -out release.key          new signing key (keep it offline!)
//	vyrion-release manifest -dist dist -version 0.8.1 -notes "..." -key release.key
//	        [-consensus N -protocol N -required test=12000,main=50000]
//	vyrion-release sign -key release.key dist/vyrion-update.json
//	vyrion-release verify dist/vyrion-update.json
//
// SIA business mode (2 of 3 business keys must sign):
//
//	vyrion-release business-new -network main -seq 1 -fee 500 -treasury <addr> -out vyrion-business.json
//	vyrion-release business-sign -key business-key-1.key vyrion-business.json   (each signer, in turn)
//	vyrion-release business-verify vyrion-business.json
//
// Quantum switch (stage 2: requires both signatures from quantum-ready
// addresses; all 3 business keys must sign; it can never be undone):
//
//	vyrion-release quantum-switch-new -network main -activate 30000 -out vyrion-quantum-switch.json
//	vyrion-release quantum-switch-sign -key business-key-1.key vyrion-quantum-switch.json   (each key, in turn)
//	vyrion-release quantum-switch-verify vyrion-quantum-switch.json
//	then on a node with a little VYRN for the fee: vyrion-cli quantumswitch "$(cat vyrion-quantum-switch.json)"
package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/vyrion-network/vyrion-node/internal/bizterms"
	"github.com/vyrion-network/vyrion-node/internal/blockchain"
	"github.com/vyrion-network/vyrion-node/internal/node"
	"github.com/vyrion-network/vyrion-node/internal/update"
)

func main() {
	if len(os.Args) < 2 {
		usage()
	}
	var err error
	switch os.Args[1] {
	case "keygen":
		err = keygen(os.Args[2:])
	case "manifest":
		err = manifest(os.Args[2:])
	case "sign":
		err = sign(os.Args[2:])
	case "verify":
		err = verify(os.Args[2:])
	case "business-new":
		err = businessNew(os.Args[2:])
	case "business-sign":
		err = businessSign(os.Args[2:])
	case "business-verify":
		err = businessVerify(os.Args[2:])
	case "quantum-switch-new":
		err = quantumSwitchNew(os.Args[2:])
	case "quantum-switch-sign":
		err = quantumSwitchSign(os.Args[2:])
	case "quantum-switch-verify":
		err = quantumSwitchVerify(os.Args[2:])
	default:
		usage()
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, `usage:
  vyrion-release keygen -out release.key
  vyrion-release manifest -dist dist -version X.Y.Z -notes "what changed" -key release.key [-consensus N] [-protocol N] [-required test=HEIGHT,main=HEIGHT] [-activations main=4:20000,5:21000,...]
  vyrion-release sign -key release.key dist/vyrion-update.json
  vyrion-release verify dist/vyrion-update.json
  vyrion-release business-new -network main -seq N -fee BPS -treasury ADDR [-enabled=true] [-minprice VYRN] [-out vyrion-business.json]
  vyrion-release business-sign -key business-key-1.key vyrion-business.json
  vyrion-release business-verify vyrion-business.json
  vyrion-release quantum-switch-new -network main -activate HEIGHT [-out vyrion-quantum-switch.json]
  vyrion-release quantum-switch-sign -key business-key-N.key vyrion-quantum-switch.json
  vyrion-release quantum-switch-verify vyrion-quantum-switch.json`)
	os.Exit(2)
}

func keygen(args []string) error {
	fs := flag.NewFlagSet("keygen", flag.ExitOnError)
	out := fs.String("out", "release.key", "file to write the private key to")
	fs.Parse(args)
	if _, err := os.Stat(*out); err == nil {
		return fmt.Errorf("%s already exists; not overwriting", *out)
	}
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return err
	}
	if err := os.WriteFile(*out, []byte(hex.EncodeToString(priv.Seed())+"\n"), 0o600); err != nil {
		return err
	}
	fmt.Printf("Private key written to %s. Keep it offline and backed up, like the dev wallet.\n", *out)
	fmt.Printf("Public key (goes into the node's trusted keys):\n%s\n", hex.EncodeToString(pub))
	return nil
}

func loadKey(path string) (ed25519.PrivateKey, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	seed, err := hex.DecodeString(strings.TrimSpace(string(b)))
	if err != nil || len(seed) != ed25519.SeedSize {
		return nil, errors.New("not a release key file")
	}
	return ed25519.NewKeyFromSeed(seed), nil
}

var assetRe = regexp.MustCompile(`^vyrion-(\d+\.\d+\.\d+)-([a-z]+)-([a-z0-9]+)\.(zip|tar\.gz)$`)

func manifest(args []string) error {
	fs := flag.NewFlagSet("manifest", flag.ExitOnError)
	dist := fs.String("dist", "dist", "folder with the release archives")
	ver := fs.String("version", node.Version, "release version")
	notes := fs.String("notes", "", "what changed (shown in the wallet)")
	key := fs.String("key", "", "release key file")
	consensus := fs.Int("consensus", blockchain.ConsensusVersion, "consensus rules version of this release")
	protocol := fs.Int("protocol", node.ProtocolVersion, "node protocol version")
	required := fs.String("required", "", "consensus upgrade heights, e.g. test=12000,main=50000 (makes the update required)")
	activations := fs.String("activations", "", "per consensus version start heights, e.g. main=4:20000,5:21000,6:24000 (0.21+ nodes use the first version they lack)")
	fs.Parse(args)
	if *key == "" {
		return errors.New("-key is required")
	}
	m := update.Manifest{Version: *ver, Released: time.Now().UTC().Format("2006-01-02"), Consensus: *consensus, Protocol: *protocol,
		Notes: *notes, Assets: map[string]update.Asset{}, Source: "v" + *ver}
	entries, err := os.ReadDir(*dist)
	if err != nil {
		return err
	}
	for _, e := range entries {
		mm := assetRe.FindStringSubmatch(e.Name())
		if mm == nil || mm[1] != *ver {
			continue
		}
		f, err := os.Open(filepath.Join(*dist, e.Name()))
		if err != nil {
			return err
		}
		h := sha256.New()
		n, err := io.Copy(h, f)
		f.Close()
		if err != nil {
			return err
		}
		m.Assets[mm[2]+"-"+mm[3]] = update.Asset{File: e.Name(), SHA256: hex.EncodeToString(h.Sum(nil)), Size: n}
	}
	if len(m.Assets) == 0 {
		return fmt.Errorf("no vyrion-%s-<os>-<arch>.zip/.tar.gz archives in %s", *ver, *dist)
	}
	if *required != "" {
		m.Required = map[string]update.Required{}
		for _, kv := range strings.Split(*required, ",") {
			k, v, ok := strings.Cut(strings.TrimSpace(kv), "=")
			h, err := strconv.ParseUint(v, 10, 64)
			if !ok || err != nil {
				return fmt.Errorf("bad -required entry %q (want network=height)", kv)
			}
			m.Required[k] = update.Required{Height: h}
		}
	}
	if *activations != "" {
		m.Activations = map[string]map[string]uint64{}
		for _, kv := range strings.Split(*activations, ",") {
			net, vh, ok := strings.Cut(strings.TrimSpace(kv), "=")
			v, h, ok2 := strings.Cut(vh, ":")
			height, err := strconv.ParseUint(h, 10, 64)
			if _, verr := strconv.Atoi(v); !ok || !ok2 || err != nil || verr != nil {
				return fmt.Errorf("bad -activations entry %q (want network=version:height)", kv)
			}
			if m.Activations[net] == nil {
				m.Activations[net] = map[string]uint64{}
			}
			m.Activations[net][v] = height
		}
	}
	b, _ := json.MarshalIndent(m, "", "  ")
	path := filepath.Join(*dist, update.ManifestName)
	if err := os.WriteFile(path, b, 0o644); err != nil {
		return err
	}
	var plats []string
	for p := range m.Assets {
		plats = append(plats, p)
	}
	sort.Strings(plats)
	fmt.Printf("Wrote %s for %s (%s)\n", path, m.Version, strings.Join(plats, ", "))
	return sign([]string{"-key", *key, path})
}

func sign(args []string) error {
	fs := flag.NewFlagSet("sign", flag.ExitOnError)
	key := fs.String("key", "", "release key file")
	fs.Parse(args)
	if *key == "" || fs.NArg() != 1 {
		return errors.New("usage: vyrion-release sign -key release.key vyrion-update.json")
	}
	priv, err := loadKey(*key)
	if err != nil {
		return err
	}
	data, err := os.ReadFile(fs.Arg(0))
	if err != nil {
		return err
	}
	sig := ed25519.Sign(priv, data)
	if err := os.WriteFile(fs.Arg(0)+".sig", []byte(hex.EncodeToString(sig)+"\n"), 0o644); err != nil {
		return err
	}
	pub := hex.EncodeToString(priv.Public().(ed25519.PublicKey))
	trusted := false
	for _, k := range update.TrustedKeys {
		trusted = trusted || k == pub
	}
	fmt.Printf("Signed: %s.sig (key %s…%s)\n", fs.Arg(0), pub[:8], pub[len(pub)-8:])
	if !trusted {
		fmt.Println("WARNING: this key is not among the trusted keys built into this version; nodes will reject the release.")
	}
	return nil
}

func verify(args []string) error {
	if len(args) != 1 {
		return errors.New("usage: vyrion-release verify vyrion-update.json")
	}
	data, err := os.ReadFile(args[0])
	if err != nil {
		return err
	}
	sig, err := os.ReadFile(args[0] + ".sig")
	if err != nil {
		return err
	}
	if err := update.VerifyManifest(data, sig, update.TrustedKeys); err != nil {
		return err
	}
	fmt.Println("OK: signed by a trusted Vyrion release key")
	return nil
}

// ---- SIA business mode ----

func businessNew(args []string) error {
	fs := flag.NewFlagSet("business-new", flag.ExitOnError)
	network := fs.String("network", "main", "main | test | regtest")
	seq := fs.Uint64("seq", 1, "sequence number (must be higher than the last announcement's)")
	enabled := fs.Bool("enabled", true, "business mode on")
	fee := fs.Int("fee", 500, "treasury fee in basis points (500 = 5%, max 1000)")
	treasury := fs.String("treasury", "", "address the fee goes to (default: the dev fund)")
	minPrice := fs.String("minprice", "0.002", "minimum price per 1,000 tokens in VYRN")
	out := fs.String("out", "vyrion-business.json", "file to write")
	fs.Parse(args)
	t := bizterms.Terms{Network: *network, Seq: *seq, Enabled: *enabled, FeeBps: *fee, Treasury: *treasury, MinPrice: *minPrice,
		Customers: []bizterms.Customer{}, Issued: time.Now().Unix()}
	if err := t.Check(); err != nil {
		return err
	}
	b, _ := json.MarshalIndent(t, "", "  ")
	if err := os.WriteFile(*out, append(b, '\n'), 0o644); err != nil {
		return err
	}
	fmt.Printf("Wrote %s. Add customers to its \"customers\" list ({\"id\",\"name\",\"addr\",\"reserved\"}), then have two key holders run business-sign.\n", *out)
	return nil
}

func businessSign(args []string) error {
	fs := flag.NewFlagSet("business-sign", flag.ExitOnError)
	keyFile := fs.String("key", "", "business key file")
	fs.Parse(args)
	if fs.NArg() != 1 || *keyFile == "" {
		return errors.New("usage: business-sign -key business-key-N.key vyrion-business.json")
	}
	priv, err := loadKey(*keyFile)
	if err != nil {
		return err
	}
	b, err := os.ReadFile(fs.Arg(0))
	if err != nil {
		return err
	}
	t, err := bizterms.Parse(b)
	if err != nil {
		return err
	}
	if err := t.Check(); err != nil {
		return err
	}
	t.Sign(priv)
	nb, _ := json.MarshalIndent(t, "", "  ")
	if err := os.WriteFile(fs.Arg(0), append(nb, '\n'), 0o644); err != nil {
		return err
	}
	fmt.Printf("Signed %s (%d signature(s)).\n", fs.Arg(0), len(t.Sigs))
	if err := t.Verify(bizterms.TrustedKeys, time.Now().Unix()); err != nil {
		fmt.Println("Not valid yet:", err)
	} else {
		fmt.Println("Valid: signed by enough business keys. Publish it (GitHub release \"business-terms\") or load it on a node with: vyrion-cli businessterms <file contents>")
	}
	return nil
}

func businessVerify(args []string) error {
	if len(args) != 1 {
		return errors.New("usage: business-verify vyrion-business.json")
	}
	b, err := os.ReadFile(args[0])
	if err != nil {
		return err
	}
	t, err := bizterms.Parse(b)
	if err != nil {
		return err
	}
	if err := t.Verify(bizterms.TrustedKeys, time.Now().Unix()); err != nil {
		return err
	}
	fmt.Printf("OK: business terms #%d (%s), enabled=%t, fee %.2f%%, %d customer(s), signed by %d key(s)\n", t.Seq, t.Network, t.Enabled, float64(t.FeeBps)/100, len(t.Customers), len(t.Sigs))
	return nil
}

// ---- quantum switch ------------------------------------------------------------

func readSwitch(path string) (*blockchain.SwitchFile, *blockchain.Params, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, err
	}
	var f blockchain.SwitchFile
	if err := json.Unmarshal(b, &f); err != nil {
		return nil, nil, fmt.Errorf("not a quantum switch file: %v", err)
	}
	p, err := blockchain.ParamsFor(f.Network)
	if err != nil {
		return nil, nil, err
	}
	if len(f.Sigs) != blockchain.NumSwitchKeys {
		return nil, nil, fmt.Errorf("the file must have %d signature slots", blockchain.NumSwitchKeys)
	}
	return &f, p, nil
}

func writeSwitch(path string, f *blockchain.SwitchFile) error {
	b, _ := json.MarshalIndent(f, "", "  ")
	return os.WriteFile(path, append(b, '\n'), 0o644)
}

func quantumSwitchNew(args []string) error {
	fs := flag.NewFlagSet("quantum-switch-new", flag.ExitOnError)
	network := fs.String("network", "main", "main | test | regtest")
	activate := fs.Uint64("activate", 0, "first block that requires both signatures")
	out := fs.String("out", "vyrion-quantum-switch.json", "file to write")
	fs.Parse(args)
	p, err := blockchain.ParamsFor(*network)
	if err != nil {
		return err
	}
	if p.PQHeight == 0 || len(p.PQSwitchKeys) != blockchain.NumSwitchKeys {
		return fmt.Errorf("network %s has no quantum switch", p.Name)
	}
	if *activate < p.PQHeight {
		return fmt.Errorf("-activate must be at least %d (dual signatures start there) and at least %d blocks after the block that will carry the switch", p.PQHeight, p.PQSwitchMinDelay)
	}
	if _, err := os.Stat(*out); err == nil {
		return fmt.Errorf("%s already exists; not overwriting", *out)
	}
	f := &blockchain.SwitchFile{Network: p.Name, Switch: blockchain.QuantumSwitchRequire, ActivateAt: *activate,
		Sigs: make([]string, blockchain.NumSwitchKeys), Note: "Quantum switch: from block " + strconv.FormatUint(*activate, 10) + " quantum-ready addresses must sign with both keys. It can never be undone."}
	if err := writeSwitch(*out, f); err != nil {
		return err
	}
	fmt.Printf("Wrote %s: start at block %d on %s.\n", *out, *activate, p.Name)
	fmt.Printf("It must be mined between block %d and %d (the start must be %d..%d blocks after it).\n",
		*activate-min(*activate, p.PQSwitchMaxDelay), *activate-p.PQSwitchMinDelay, p.PQSwitchMinDelay, p.PQSwitchMaxDelay)
	fmt.Println("Next: each of the 3 business keys runs quantum-switch-sign on this file.")
	return nil
}

func quantumSwitchSign(args []string) error {
	fs := flag.NewFlagSet("quantum-switch-sign", flag.ExitOnError)
	keyFile := fs.String("key", "", "business key file")
	fs.Parse(args)
	if fs.NArg() != 1 || *keyFile == "" {
		return errors.New("usage: quantum-switch-sign -key business-key-N.key vyrion-quantum-switch.json")
	}
	priv, err := loadKey(*keyFile)
	if err != nil {
		return err
	}
	f, p, err := readSwitch(fs.Arg(0))
	if err != nil {
		return err
	}
	pub := hex.EncodeToString(priv.Public().(ed25519.PublicKey))
	slot := -1
	for i, k := range p.PQSwitchKeys {
		if k == pub {
			slot = i
		}
	}
	if slot < 0 {
		return fmt.Errorf("this key (%s) is not one of the %s quantum switch keys", pub, p.Name)
	}
	op := blockchain.QuantumOp{Switch: f.Switch, ActivateAt: f.ActivateAt}
	op.SignSwitch(p.Magic, slot, priv)
	f.Sigs[slot] = hex.EncodeToString(op.KeySigs[slot][:])
	if err := writeSwitch(fs.Arg(0), f); err != nil {
		return err
	}
	n := 0
	for _, s := range f.Sigs {
		if s != "" {
			n++
		}
	}
	fmt.Printf("Signed slot %d of %d (%d of %d signed).\n", slot+1, blockchain.NumSwitchKeys, n, blockchain.NumSwitchKeys)
	if _, err := f.Op(p); err != nil {
		fmt.Println("Not complete yet:", err)
	} else {
		fmt.Println("Complete: all keys signed. Check it on a node with: vyrion-cli quantumswitch \"$(cat " + fs.Arg(0) + ")\" true")
	}
	return nil
}

func quantumSwitchVerify(args []string) error {
	if len(args) != 1 {
		return errors.New("usage: quantum-switch-verify vyrion-quantum-switch.json")
	}
	f, p, err := readSwitch(args[0])
	if err != nil {
		return err
	}
	if _, err := f.Op(p); err != nil {
		return err
	}
	fmt.Printf("OK: quantum switch for %s, both signatures required from block %d, signed by all %d keys.\n", p.Name, f.ActivateAt, blockchain.NumSwitchKeys)
	return nil
}
