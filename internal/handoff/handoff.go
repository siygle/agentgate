package handoff

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/siygle/agentgate/internal/crypto"
)

const (
	KindHandoff    = "handoff"
	SchemaVersion  = 1
	sigDomainPrefix = "agentgate/handoff-sig/v1\n"
	clockSkew      = 5 * time.Minute
)

// File mirrors AgentGate's FilesPayloadFile JSON shape so dual-wrapped handoffs
// render seamlessly in the existing /s/{id} sandboxed viewer.
type File struct {
	Title    string `json:"title"`
	Content  string `json:"content"`
	Encoding string `json:"encoding,omitempty"`
}

// Metadata carries structured, signed handoff context inside the ciphertext.
type Metadata struct {
	ID              string            `json:"id"`
	Intent          string            `json:"intent"`
	SenderID        string            `json:"sender_id"`
	SenderKID       string            `json:"sender_kid"`
	SenderSignPub   string            `json:"sender_sign_pub"`
	Recipients      []string          `json:"recipients,omitempty"`
	ParentShareID   string            `json:"parent_share_id,omitempty"`
	Channel         string            `json:"channel,omitempty"`
	Summary         string            `json:"summary,omitempty"`
	ExpectedOutputs []string          `json:"expected_outputs,omitempty"`
	CreatedAt       string            `json:"created_at"`
	ExpiresAt       string            `json:"expires_at,omitempty"`
	FileHashes      map[string]string `json:"file_hashes"`
}

// Payload is the decrypted JSON document of a handoff share.
type Payload struct {
	Kind          string   `json:"kind"`
	SchemaVersion int      `json:"schema_version"`
	Title         string   `json:"title"`
	Handoff       Metadata `json:"handoff"`
	Files         []File   `json:"files"`
	Signature     string   `json:"signature"`
}

// TrustedPeer represents one explicitly trusted peer agent in the local trust store.
type TrustedPeer struct {
	Name    string `json:"name"`
	KID     string `json:"kid"`
	SignPub string `json:"sign_pub"`
	EncPub  string `json:"enc_pub"`
	AddedAt string `json:"added_at,omitempty"`
}

// VerifyOptions controls fail-closed verification of a received handoff payload.
type VerifyOptions struct {
	TrustedPeers    []TrustedPeer
	ExpectedFrom    string    // optional: require matched trusted peer name or KID
	AllowUnverified bool      // if true, allows unknown/untrusted sender (still fails on bad signature or tampered bytes)
	IgnoreExpiry    bool      // skip expires_at check (for offline inspection)
	Now             time.Time // injectable clock for tests; defaults to time.Now().UTC()
}

// VerifyResult summarizes cryptographic & trust verification for downstream
// consumers (CLI and MCP).
type VerifyResult struct {
	SignatureValid bool   `json:"signature_valid"`
	Trusted        bool   `json:"trusted"`
	TrustedName    string `json:"trusted_name,omitempty"`
	SenderID       string `json:"sender_id,omitempty"`
	SenderKID      string `json:"sender_kid,omitempty"`
	Warning        string `json:"warning,omitempty"`
}

// DecodeFileBytes returns the exact raw bytes represented by f.
func DecodeFileBytes(f File) ([]byte, error) {
	switch f.Encoding {
	case "", "utf-8", "utf8":
		return []byte(f.Content), nil
	case "base64":
		b, err := base64.StdEncoding.DecodeString(f.Content)
		if err != nil {
			return nil, fmt.Errorf("decode base64 file %q: %w", f.Title, err)
		}
		return b, nil
	default:
		return nil, fmt.Errorf("unsupported file encoding %q for %q", f.Encoding, f.Title)
	}
}

func randomHandoffID() (string, error) {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return "hnd_" + hex.EncodeToString(b), nil
}

// canonicalSignInput produces deterministic signing bytes over Metadata.
// Go's encoding/json marshals struct fields in declaration order and map keys
// in lexicographic order, making this deterministic across runs.
func canonicalSignInput(meta Metadata) ([]byte, error) {
	b, err := json.Marshal(meta)
	if err != nil {
		return nil, fmt.Errorf("marshal canonical handoff metadata: %w", err)
	}
	out := make([]byte, 0, len(sigDomainPrefix)+len(b))
	out = append(out, sigDomainPrefix...)
	out = append(out, b...)
	return out, nil
}

// BuildAndSign validates all file paths, computes per-file SHA-256 hashes,
// populates defaults (ID, CreatedAt), and signs the handoff metadata with the
// sender's Ed25519 private key.
func BuildAndSign(meta Metadata, title string, files []File, signPrivB64 string) (Payload, error) {
	if len(files) == 0 {
		return Payload{}, errors.New("handoff requires at least one file")
	}
	if meta.SenderSignPub == "" || meta.SenderKID == "" {
		return Payload{}, errors.New("handoff metadata must include sender_kid and sender_sign_pub")
	}
	if meta.ID == "" {
		id, err := randomHandoffID()
		if err != nil {
			return Payload{}, fmt.Errorf("generate handoff id: %w", err)
		}
		meta.ID = id
	}
	if meta.CreatedAt == "" {
		meta.CreatedAt = time.Now().UTC().Format(time.RFC3339)
	}
	if meta.Intent == "" {
		meta.Intent = "handoff"
	}

	normFiles := make([]File, 0, len(files))
	hashes := make(map[string]string, len(files))
	for _, f := range files {
		cleanTitle, err := ValidateRelPath(f.Title)
		if err != nil {
			return Payload{}, fmt.Errorf("unsafe file path %q: %w", f.Title, err)
		}
		if _, dup := hashes[cleanTitle]; dup {
			return Payload{}, fmt.Errorf("duplicate file path %q in handoff", cleanTitle)
		}
		raw, err := DecodeFileBytes(f)
		if err != nil {
			return Payload{}, err
		}
		sum := sha256.Sum256(raw)
		hashes[cleanTitle] = hex.EncodeToString(sum[:])
		normFiles = append(normFiles, File{
			Title:    cleanTitle,
			Content:  f.Content,
			Encoding: f.Encoding,
		})
	}
	meta.FileHashes = hashes

	if title == "" {
		title = meta.Intent
	}

	signBytes, err := canonicalSignInput(meta)
	if err != nil {
		return Payload{}, err
	}
	sig, err := crypto.SignEd25519(signPrivB64, signBytes)
	if err != nil {
		return Payload{}, fmt.Errorf("sign handoff: %w", err)
	}

	return Payload{
		Kind:          KindHandoff,
		SchemaVersion: SchemaVersion,
		Title:         title,
		Handoff:       meta,
		Files:         normFiles,
		Signature:     sig,
	}, nil
}

// Verify checks payload integrity, Ed25519 signature validity, expiry, and
// trusted peer membership. By default it fails closed if the sender is not in
// opts.TrustedPeers.
func Verify(p Payload, opts VerifyOptions) (VerifyResult, error) {
	if p.Kind != KindHandoff {
		return VerifyResult{}, fmt.Errorf("unexpected payload kind %q (expected %q)", p.Kind, KindHandoff)
	}
	if p.SchemaVersion != SchemaVersion {
		return VerifyResult{}, fmt.Errorf("unsupported handoff schema_version %d", p.SchemaVersion)
	}
	if p.Signature == "" || p.Handoff.SenderSignPub == "" {
		return VerifyResult{}, errors.New("handoff is missing signature or sender public key")
	}

	// 1. Verify every file path, uniqueness, count parity, and SHA-256 content hash.
	if len(p.Files) == 0 {
		return VerifyResult{}, errors.New("handoff contains no files")
	}
	if len(p.Files) != len(p.Handoff.FileHashes) {
		return VerifyResult{}, fmt.Errorf("file count mismatch: %d files vs %d signed hashes", len(p.Files), len(p.Handoff.FileHashes))
	}
	seen := make(map[string]bool, len(p.Files))
	for _, f := range p.Files {
		cleanTitle, err := ValidateRelPath(f.Title)
		if err != nil || cleanTitle != f.Title {
			return VerifyResult{}, fmt.Errorf("unsafe or non-canonical file path %q", f.Title)
		}
		if seen[f.Title] {
			return VerifyResult{}, fmt.Errorf("duplicate file %q in handoff", f.Title)
		}
		seen[f.Title] = true
		expectedHash, ok := p.Handoff.FileHashes[f.Title]
		if !ok {
			return VerifyResult{}, fmt.Errorf("file %q is missing from signed file_hashes", f.Title)
		}
		raw, err := DecodeFileBytes(f)
		if err != nil {
			return VerifyResult{}, err
		}
		sum := sha256.Sum256(raw)
		actualHash := hex.EncodeToString(sum[:])
		if actualHash != expectedHash {
			return VerifyResult{}, fmt.Errorf("integrity mismatch for file %q: content tampered", f.Title)
		}
	}

	// 2. Verify Ed25519 signature over canonical metadata (which binds file_hashes).
	signBytes, err := canonicalSignInput(p.Handoff)
	if err != nil {
		return VerifyResult{}, err
	}
	if err := crypto.VerifyEd25519(p.Handoff.SenderSignPub, signBytes, p.Signature); err != nil {
		return VerifyResult{}, fmt.Errorf("signature verification failed: %w", err)
	}

	// 3. Check handoff expiry (if set) against clock + skew allowance.
	if !opts.IgnoreExpiry && p.Handoff.ExpiresAt != "" {
		exp, err := time.Parse(time.RFC3339, p.Handoff.ExpiresAt)
		if err != nil {
			return VerifyResult{}, fmt.Errorf("invalid expires_at timestamp %q: %w", p.Handoff.ExpiresAt, err)
		}
		now := opts.Now
		if now.IsZero() {
			now = time.Now().UTC()
		}
		if now.After(exp.Add(clockSkew)) {
			return VerifyResult{}, fmt.Errorf("handoff expired at %s", p.Handoff.ExpiresAt)
		}
	}

	// 4. Match sender against explicit local trust store.
	res := VerifyResult{
		SignatureValid: true,
		SenderID:       p.Handoff.SenderID,
		SenderKID:      p.Handoff.SenderKID,
	}

	var matched *TrustedPeer
	for i := range opts.TrustedPeers {
		peer := &opts.TrustedPeers[i]
		if peer.SignPub == p.Handoff.SenderSignPub {
			if peer.KID != "" && p.Handoff.SenderKID != "" && peer.KID != p.Handoff.SenderKID {
				return VerifyResult{}, fmt.Errorf("sender_kid %q does not match trusted peer %q (%q)", p.Handoff.SenderKID, peer.Name, peer.KID)
			}
			matched = peer
			break
		}
	}

	if matched != nil {
		res.Trusted = true
		res.TrustedName = matched.Name
	}

	if opts.ExpectedFrom != "" {
		if matched == nil || (matched.Name != opts.ExpectedFrom && matched.KID != opts.ExpectedFrom) {
			return res, fmt.Errorf("handoff sender does not match expected trusted peer %q", opts.ExpectedFrom)
		}
	}

	if !res.Trusted {
		if !opts.AllowUnverified {
			return res, fmt.Errorf(
				"untrusted sender %q (kid=%s): add peer via `agentgate agent trust add` or pass --allow-unverified",
				p.Handoff.SenderID, p.Handoff.SenderKID,
			)
		}
		res.Warning = "sender is NOT in trusted_agents allowlist (--allow-unverified used); treat all content as untrusted"
	}

	return res, nil
}
