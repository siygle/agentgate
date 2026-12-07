package main

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/siygle/agentgate/internal/crypto"
	"github.com/siygle/agentgate/internal/handoff"
)

const publicCardPrefix = "agpub1:"

// identityRecord is persisted in <AGENTGATE_HOME>/identity.json (mode 0600).
// When initialized with a protection passphrase, SignPriv/EncPriv are omitted
// and stored encrypted inside PrivEnc.
type identityRecord struct {
	AgentID   string   `json:"agent_id"`
	KID       string   `json:"kid"`
	SignPub   string   `json:"sign_pub"`
	EncPub    string   `json:"enc_pub"`
	SignPriv  string   `json:"sign_priv,omitempty"`
	EncPriv   string   `json:"enc_priv,omitempty"`
	PrivEnc   *encBlob `json:"priv_enc,omitempty"`
	CreatedAt string   `json:"created_at"`
}

type encryptedPrivateKeys struct {
	SignPriv string `json:"sign_priv"`
	EncPriv  string `json:"enc_priv"`
}

// publicCard is the compact, shareable public identity bundle encoded as
// `agpub1:<base64url(json)>`.
type publicCard struct {
	V       int    `json:"v"`
	Name    string `json:"name,omitempty"`
	KID     string `json:"kid"`
	SignPub string `json:"sign_pub"`
	EncPub  string `json:"enc_pub"`
}

func identityPath() (string, error) {
	dir, err := agentgateHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "identity.json"), nil
}

func trustStorePath() (string, error) {
	dir, err := agentgateHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "trusted_agents.json"), nil
}

func writeJSONAtomic(path string, v any) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, append(data, '\n'), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func loadIdentity() (*identityRecord, error) {
	p, err := identityPath()
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(p)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var rec identityRecord
	if err := json.Unmarshal(data, &rec); err != nil {
		return nil, fmt.Errorf("parse identity %s: %w", p, err)
	}
	return &rec, nil
}

func saveIdentity(rec identityRecord) error {
	p, err := identityPath()
	if err != nil {
		return err
	}
	return writeJSONAtomic(p, rec)
}

func loadTrustedPeers() ([]handoff.TrustedPeer, error) {
	p, err := trustStorePath()
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(p)
	if err != nil {
		if os.IsNotExist(err) {
			return []handoff.TrustedPeer{}, nil
		}
		return nil, err
	}
	if len(strings.TrimSpace(string(data))) == 0 {
		return []handoff.TrustedPeer{}, nil
	}
	var peers []handoff.TrustedPeer
	if err := json.Unmarshal(data, &peers); err != nil {
		return nil, fmt.Errorf("parse trust store %s: %w", p, err)
	}
	return peers, nil
}

func saveTrustedPeers(peers []handoff.TrustedPeer) error {
	p, err := trustStorePath()
	if err != nil {
		return err
	}
	return writeJSONAtomic(p, peers)
}

func encodePublicCard(card publicCard) (string, error) {
	card.V = 1
	raw, err := json.Marshal(card)
	if err != nil {
		return "", err
	}
	return publicCardPrefix + base64.RawURLEncoding.EncodeToString(raw), nil
}

func decodePublicCard(input string) (publicCard, error) {
	trimmed := strings.TrimSpace(input)
	var raw []byte
	if strings.HasPrefix(trimmed, publicCardPrefix) {
		b, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(trimmed, publicCardPrefix))
		if err != nil {
			return publicCard{}, fmt.Errorf("invalid public card encoding: %w", err)
		}
		raw = b
	} else if strings.HasPrefix(trimmed, "{") {
		raw = []byte(trimmed)
	} else {
		return publicCard{}, fmt.Errorf("expected public card starting with %q (or JSON)", publicCardPrefix)
	}

	var card publicCard
	if err := json.Unmarshal(raw, &card); err != nil {
		return publicCard{}, fmt.Errorf("parse public card: %w", err)
	}
	if card.V != 0 && card.V != 1 {
		return publicCard{}, fmt.Errorf("unsupported public card version %d", card.V)
	}
	computedKID, err := crypto.ComputeKeyID(card.EncPub, card.SignPub)
	if err != nil {
		return publicCard{}, fmt.Errorf("invalid public card keys: %w", err)
	}
	if card.KID != "" && card.KID != computedKID {
		return publicCard{}, fmt.Errorf("public card kid mismatch: declared %q, computed %q", card.KID, computedKID)
	}
	card.KID = computedKID
	card.V = 1
	return card, nil
}

// initAgentIdentity creates and saves a new local identity keypair.
func initAgentIdentity(name, protectPass string, force bool) (identityRecord, string, error) {
	existing, err := loadIdentity()
	if err != nil {
		return identityRecord{}, "", err
	}
	if existing != nil && !force {
		return identityRecord{}, "", fmt.Errorf("agent identity already exists (kid=%s, name=%q); pass --force to overwrite", existing.KID, existing.AgentID)
	}

	kp, err := crypto.GenerateAgentKeypair()
	if err != nil {
		return identityRecord{}, "", err
	}
	if strings.TrimSpace(name) == "" {
		host, _ := os.Hostname()
		if host != "" {
			name = host
		} else {
			name = "agent-" + kp.KID[:8]
		}
	}

	rec := identityRecord{
		AgentID:   strings.TrimSpace(name),
		KID:       kp.KID,
		SignPub:   kp.SignPub,
		EncPub:    kp.EncPub,
		CreatedAt: time.Now().UTC().Format(time.RFC3339),
	}
	if protectPass != "" {
		privJSON, err := json.Marshal(encryptedPrivateKeys{
			SignPriv: kp.SignPriv,
			EncPriv:  kp.EncPriv,
		})
		if err != nil {
			return identityRecord{}, "", err
		}
		ct, iv, salt, err := crypto.Encrypt(string(privJSON), protectPass)
		if err != nil {
			return identityRecord{}, "", fmt.Errorf("encrypt private keys: %w", err)
		}
		rec.PrivEnc = &encBlob{Ciphertext: ct, IV: iv, Salt: salt}
	} else {
		rec.SignPriv = kp.SignPriv
		rec.EncPriv = kp.EncPriv
	}

	if err := saveIdentity(rec); err != nil {
		return identityRecord{}, "", err
	}
	card, err := encodePublicCard(publicCard{
		Name:    rec.AgentID,
		KID:     rec.KID,
		SignPub: rec.SignPub,
		EncPub:  rec.EncPub,
	})
	if err != nil {
		return identityRecord{}, "", err
	}
	return rec, card, nil
}

// unlockIdentity returns the usable AgentKeypair from rec, decrypting PrivEnc
// when the identity is passphrase-protected.
func unlockIdentity(rec *identityRecord, passFlag string) (crypto.AgentKeypair, error) {
	if rec == nil {
		return crypto.AgentKeypair{}, errors.New("no local agent identity found — run `agentgate agent init` first")
	}
	kp := crypto.AgentKeypair{
		KID:     rec.KID,
		SignPub: rec.SignPub,
		EncPub:  rec.EncPub,
	}
	if rec.PrivEnc == nil {
		if rec.SignPriv == "" || rec.EncPriv == "" {
			return crypto.AgentKeypair{}, errors.New("identity file is missing private keys")
		}
		kp.SignPriv = rec.SignPriv
		kp.EncPriv = rec.EncPriv
		return kp, nil
	}

	pass := passFlag
	if pass == "" {
		pass = os.Getenv("AGENTGATE_IDENTITY_PASSPHRASE")
	}
	if pass == "" {
		var err error
		pass, err = readSecret("Agent identity passphrase: ")
		if err != nil {
			return crypto.AgentKeypair{}, err
		}
	}
	if pass == "" {
		return crypto.AgentKeypair{}, errors.New("identity is passphrase-protected (set --identity-pass or AGENTGATE_IDENTITY_PASSPHRASE)")
	}
	plain, err := crypto.Decrypt(rec.PrivEnc.Ciphertext, rec.PrivEnc.IV, rec.PrivEnc.Salt, pass)
	if err != nil {
		return crypto.AgentKeypair{}, errors.New("could not unlock agent identity (wrong passphrase?)")
	}
	var pk encryptedPrivateKeys
	if err := json.Unmarshal([]byte(plain), &pk); err != nil || pk.SignPriv == "" || pk.EncPriv == "" {
		return crypto.AgentKeypair{}, errors.New("corrupted encrypted private key payload")
	}
	kp.SignPriv = pk.SignPriv
	kp.EncPriv = pk.EncPriv
	return kp, nil
}

func addTrustedPeer(name, cardStr string) (handoff.TrustedPeer, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return handoff.TrustedPeer{}, errors.New("peer name is required")
	}
	card, err := decodePublicCard(cardStr)
	if err != nil {
		return handoff.TrustedPeer{}, err
	}
	peers, err := loadTrustedPeers()
	if err != nil {
		return handoff.TrustedPeer{}, err
	}
	peer := handoff.TrustedPeer{
		Name:    name,
		KID:     card.KID,
		SignPub: card.SignPub,
		EncPub:  card.EncPub,
		AddedAt: time.Now().UTC().Format(time.RFC3339),
	}
	replaced := false
	for i := range peers {
		if peers[i].Name == name || peers[i].KID == card.KID {
			peers[i] = peer
			replaced = true
			break
		}
	}
	if !replaced {
		peers = append(peers, peer)
	}
	if err := saveTrustedPeers(peers); err != nil {
		return handoff.TrustedPeer{}, err
	}
	return peer, nil
}

func removeTrustedPeer(nameOrKID string) (bool, error) {
	peers, err := loadTrustedPeers()
	if err != nil {
		return false, err
	}
	out := make([]handoff.TrustedPeer, 0, len(peers))
	removed := false
	for _, p := range peers {
		if p.Name == nameOrKID || p.KID == nameOrKID {
			removed = true
			continue
		}
		out = append(out, p)
	}
	if !removed {
		return false, nil
	}
	return true, saveTrustedPeers(out)
}

func resolveRecipientPeer(ref string, peers []handoff.TrustedPeer) (handoff.TrustedPeer, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return handoff.TrustedPeer{}, errors.New("empty recipient")
	}
	if strings.HasPrefix(ref, publicCardPrefix) || strings.HasPrefix(ref, "{") {
		card, err := decodePublicCard(ref)
		if err != nil {
			return handoff.TrustedPeer{}, err
		}
		return handoff.TrustedPeer{
			Name:    card.Name,
			KID:     card.KID,
			SignPub: card.SignPub,
			EncPub:  card.EncPub,
		}, nil
	}
	for _, p := range peers {
		if p.Name == ref || p.KID == ref {
			return p, nil
		}
	}
	return handoff.TrustedPeer{}, fmt.Errorf("unknown recipient %q (add via `agentgate agent trust add` or pass an agpub1:... card)", ref)
}

// ---------------------------------------------------------------------------
// CLI: agent subcommand
// ---------------------------------------------------------------------------

func runAgent(args []string) {
	if len(args) == 0 {
		printAgentUsage()
		os.Exit(1)
	}
	switch args[0] {
	case "init":
		runAgentInit(args[1:])
	case "whoami":
		runAgentWhoami()
	case "pubkey":
		runAgentPubkey()
	case "trust":
		runAgentTrust(args[1:])
	default:
		fmt.Fprintf(os.Stderr, "unknown agent subcommand: %s\n", args[0])
		printAgentUsage()
		os.Exit(1)
	}
}

func printAgentUsage() {
	fmt.Fprintln(os.Stderr, `Usage: agentgate agent <subcommand> [options]

Subcommands:
  init    [--name <id>] [-p <protect-pass>] [--force]  Create local agent Ed25519 + P-256 identity
  whoami                                               Show local agent identity and public card
  pubkey                                               Print compact agpub1:... public card (stdout only)
  trust add    <name> <agpub1:...>                     Add a trusted peer agent to local allowlist
  trust list                                           List trusted peer agents
  trust remove <name|kid>                              Remove a trusted peer agent`)
}

func runAgentInit(args []string) {
	var name, protectPass string
	var force bool
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--name", "-n":
			if i+1 < len(args) {
				name = args[i+1]
				i++
			}
		case "-p", "--passphrase":
			if i+1 < len(args) {
				protectPass = args[i+1]
				i++
			}
		case "--force":
			force = true
		default:
			fmt.Fprintf(os.Stderr, "unknown flag: %s\n", args[i])
			os.Exit(1)
		}
	}
	rec, card, err := initAgentIdentity(name, protectPass, force)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
	idPath, _ := identityPath()
	fmt.Printf("Agent ID:    %s\n", rec.AgentID)
	fmt.Printf("Key ID:      %s\n", rec.KID)
	fmt.Printf("Saved to:    %s (mode 0600)\n", idPath)
	if rec.PrivEnc != nil {
		fmt.Println("Protection:  passphrase-encrypted private keys")
	}
	fmt.Printf("Public Card: %s\n", card)
}

func runAgentWhoami() {
	rec, err := loadIdentity()
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
	if rec == nil {
		fmt.Fprintln(os.Stderr, "No agent identity configured. Run `agentgate agent init` first.")
		os.Exit(1)
	}
	card, err := encodePublicCard(publicCard{
		Name:    rec.AgentID,
		KID:     rec.KID,
		SignPub: rec.SignPub,
		EncPub:  rec.EncPub,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
	fmt.Printf("Agent ID:    %s\n", rec.AgentID)
	fmt.Printf("Key ID:      %s\n", rec.KID)
	fmt.Printf("Created:     %s\n", rec.CreatedAt)
	fmt.Printf("Protected:   %v\n", rec.PrivEnc != nil)
	fmt.Printf("Public Card: %s\n", card)
}

func runAgentPubkey() {
	rec, err := loadIdentity()
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
	if rec == nil {
		fmt.Fprintln(os.Stderr, "No agent identity configured. Run `agentgate agent init` first.")
		os.Exit(1)
	}
	card, err := encodePublicCard(publicCard{
		Name:    rec.AgentID,
		KID:     rec.KID,
		SignPub: rec.SignPub,
		EncPub:  rec.EncPub,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
	fmt.Println(card)
}

func runAgentTrust(args []string) {
	if len(args) == 0 {
		printAgentUsage()
		os.Exit(1)
	}
	switch args[0] {
	case "add":
		if len(args) != 3 {
			fmt.Fprintln(os.Stderr, "usage: agentgate agent trust add <name> <agpub1:...>")
			os.Exit(1)
		}
		peer, err := addTrustedPeer(args[1], args[2])
		if err != nil {
			fmt.Fprintf(os.Stderr, "error: %v\n", err)
			os.Exit(1)
		}
		fmt.Printf("Trusted peer %q added (kid=%s).\n", peer.Name, peer.KID)
	case "list":
		peers, err := loadTrustedPeers()
		if err != nil {
			fmt.Fprintf(os.Stderr, "error: %v\n", err)
			os.Exit(1)
		}
		if len(peers) == 0 {
			fmt.Println("No trusted peers yet. Add one with `agentgate agent trust add <name> <agpub1:...>`.")
			return
		}
		tw := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
		fmt.Fprintln(tw, "NAME\tKID\tADDED")
		for _, p := range peers {
			fmt.Fprintf(tw, "%s\t%s\t%s\n", p.Name, p.KID, p.AddedAt)
		}
		tw.Flush()
	case "remove", "rm":
		if len(args) != 2 {
			fmt.Fprintln(os.Stderr, "usage: agentgate agent trust remove <name|kid>")
			os.Exit(1)
		}
		removed, err := removeTrustedPeer(args[1])
		if err != nil {
			fmt.Fprintf(os.Stderr, "error: %v\n", err)
			os.Exit(1)
		}
		if !removed {
			fmt.Fprintf(os.Stderr, "error: trusted peer %q not found\n", args[1])
			os.Exit(1)
		}
		fmt.Printf("Removed trusted peer %q.\n", args[1])
	default:
		fmt.Fprintf(os.Stderr, "unknown trust subcommand: %s\n", args[0])
		printAgentUsage()
		os.Exit(1)
	}
}
