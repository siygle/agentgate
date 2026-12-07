package crypto

import (
	"crypto/ecdh"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
)

// AgentKeypair holds an agent's asymmetric identity:
//   - Ed25519 for signing outgoing handoffs (sender authentication)
//   - ECDH P-256 for receiving encrypted DEK wraps (confidentiality)
//
// All key fields use standard base64 encoding.
type AgentKeypair struct {
	KID      string `json:"kid"`
	SignPub  string `json:"sign_pub"`  // 32-byte Ed25519 public key
	SignPriv string `json:"sign_priv"` // 64-byte Ed25519 private key
	EncPub   string `json:"enc_pub"`   // 65-byte uncompressed P-256 public key
	EncPriv  string `json:"enc_priv"`  // PKCS8 DER P-256 private key
}

// RecipientTarget identifies an agent recipient for DEK wrapping.
type RecipientTarget struct {
	KID    string
	EncPub string
}

// EnvelopeOptions controls how EncryptEnvelopeWithOptions wraps the content DEK.
// At least one of Passphrase or Recipients must be provided.
type EnvelopeOptions struct {
	Passphrase  string
	RecoveryPub string
	Recipients  []RecipientTarget
}

// ComputeKeyID returns a deterministic 16-hex-character fingerprint binding an
// agent's P-256 encryption public key and Ed25519 signing public key.
func ComputeKeyID(encPubB64, signPubB64 string) (string, error) {
	encBytes, err := base64.StdEncoding.DecodeString(encPubB64)
	if err != nil {
		return "", fmt.Errorf("decode enc_pub: %w", err)
	}
	if _, err := ecdh.P256().NewPublicKey(encBytes); err != nil {
		return "", fmt.Errorf("invalid P-256 enc_pub: %w", err)
	}
	signBytes, err := base64.StdEncoding.DecodeString(signPubB64)
	if err != nil {
		return "", fmt.Errorf("decode sign_pub: %w", err)
	}
	if len(signBytes) != ed25519.PublicKeySize {
		return "", fmt.Errorf("invalid Ed25519 sign_pub length: got %d, want %d", len(signBytes), ed25519.PublicKeySize)
	}

	h := sha256.New()
	h.Write([]byte("agentgate/kid/v1:"))
	h.Write(encBytes)
	h.Write(signBytes)
	sum := h.Sum(nil)
	return hex.EncodeToString(sum[:8]), nil
}

// GenerateAgentKeypair creates a fresh Ed25519 + ECDH P-256 identity keypair.
func GenerateAgentKeypair() (AgentKeypair, error) {
	signPub, signPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return AgentKeypair{}, fmt.Errorf("generate Ed25519 key: %w", err)
	}
	encPrivB64, encPubB64, err := GenerateRecoveryKey()
	if err != nil {
		return AgentKeypair{}, fmt.Errorf("generate P-256 key: %w", err)
	}
	signPubB64 := base64.StdEncoding.EncodeToString(signPub)
	signPrivB64 := base64.StdEncoding.EncodeToString(signPriv)
	kid, err := ComputeKeyID(encPubB64, signPubB64)
	if err != nil {
		return AgentKeypair{}, err
	}
	return AgentKeypair{
		KID:      kid,
		SignPub:  signPubB64,
		SignPriv: signPrivB64,
		EncPub:   encPubB64,
		EncPriv:  encPrivB64,
	}, nil
}

// EncryptEnvelopeWithOptions encrypts plaintext into a v2 Envelope with
// optional passphrase wrap, optional recovery wrap, and optional per-recipient
// ECIES P-256 wraps.
//
// When Passphrase is empty (recipient-only share), Salt is populated with a
// random 16-byte sentinel so existing servers that validate non-empty
// ciphertext/iv/salt accept the envelope unchanged.
func EncryptEnvelopeWithOptions(plaintext string, opts EnvelopeOptions) (Envelope, error) {
	if opts.Passphrase == "" && len(opts.Recipients) == 0 {
		return Envelope{}, errors.New("at least one passphrase or recipient is required")
	}

	dek := make([]byte, keyLen)
	if _, err := rand.Read(dek); err != nil {
		return Envelope{}, fmt.Errorf("generate dek: %w", err)
	}
	ct, ivC, err := aesGCMSeal(dek, []byte(plaintext))
	if err != nil {
		return Envelope{}, fmt.Errorf("encrypt content: %w", err)
	}

	env := Envelope{
		V:          2,
		Ciphertext: base64.StdEncoding.EncodeToString(ct),
		IV:         base64.StdEncoding.EncodeToString(ivC),
	}

	if opts.Passphrase != "" {
		salt, ivP, wrapPass, err := WrapDEKPassphrase(dek, opts.Passphrase)
		if err != nil {
			return Envelope{}, err
		}
		env.Salt = salt
		env.IVP = ivP
		env.WrapPass = wrapPass
	} else {
		sentinel := make([]byte, saltLen)
		if _, err := rand.Read(sentinel); err != nil {
			return Envelope{}, fmt.Errorf("generate salt sentinel: %w", err)
		}
		env.Salt = base64.StdEncoding.EncodeToString(sentinel)
	}

	if opts.RecoveryPub != "" {
		w, err := eciesWrap(opts.RecoveryPub, dek)
		if err != nil {
			return Envelope{}, fmt.Errorf("wrap to recovery key: %w", err)
		}
		env.WrapRecov = &w
	}

	if len(opts.Recipients) > 0 {
		seen := make(map[string]bool, len(opts.Recipients))
		wraps := make([]RecipientWrap, 0, len(opts.Recipients))
		for _, r := range opts.Recipients {
			if r.KID == "" || r.EncPub == "" {
				return Envelope{}, errors.New("recipient must include both kid and enc_pub")
			}
			if seen[r.KID] {
				continue
			}
			seen[r.KID] = true
			w, err := eciesWrapWithInfo(r.EncPub, dek, recipientHKDFInfo)
			if err != nil {
				return Envelope{}, fmt.Errorf("wrap to recipient %s: %w", r.KID, err)
			}
			wraps = append(wraps, RecipientWrap{
				KID: r.KID,
				EPK: w.EPK,
				IV:  w.IV,
				CT:  w.CT,
			})
		}
		env.WrapRecipients = wraps
	}

	return env, nil
}

// UnwrapDEKRecipient unwraps the content DEK from env.WrapRecipients using the
// recipient's P-256 private key. When kid is non-empty, only wraps matching kid
// are attempted; otherwise every recipient wrap is tried.
func UnwrapDEKRecipient(env Envelope, kid, encPrivB64 string) ([]byte, error) {
	if len(env.WrapRecipients) == 0 {
		return nil, errors.New("envelope has no recipient wraps")
	}
	matched := false
	for _, w := range env.WrapRecipients {
		if kid != "" && w.KID != kid {
			continue
		}
		matched = true
		dek, err := eciesUnwrapWithInfo(w.EPK, w.IV, w.CT, encPrivB64, recipientHKDFInfo)
		if err == nil {
			return dek, nil
		}
	}
	if !matched {
		return nil, fmt.Errorf("no recipient wrap found for key id %q", kid)
	}
	return nil, errors.New("failed to unwrap DEK for recipient")
}

// DecryptEnvelopeRecipient decrypts a v2 Envelope using a recipient's P-256
// private key.
func DecryptEnvelopeRecipient(env Envelope, kid, encPrivB64 string) (string, error) {
	dek, err := UnwrapDEKRecipient(env, kid, encPrivB64)
	if err != nil {
		return "", err
	}
	return DecryptContentWithDEK(env, dek)
}

// SignEd25519 signs message with a base64-encoded 64-byte Ed25519 private key
// and returns the standard base64 signature.
func SignEd25519(signPrivB64 string, message []byte) (string, error) {
	privBytes, err := base64.StdEncoding.DecodeString(signPrivB64)
	if err != nil {
		return "", fmt.Errorf("decode sign_priv: %w", err)
	}
	if len(privBytes) != ed25519.PrivateKeySize {
		return "", fmt.Errorf("invalid Ed25519 private key length: got %d, want %d", len(privBytes), ed25519.PrivateKeySize)
	}
	sig := ed25519.Sign(ed25519.PrivateKey(privBytes), message)
	return base64.StdEncoding.EncodeToString(sig), nil
}

// VerifyEd25519 verifies a base64-encoded Ed25519 signature over message.
func VerifyEd25519(signPubB64 string, message []byte, sigB64 string) error {
	pubBytes, err := base64.StdEncoding.DecodeString(signPubB64)
	if err != nil {
		return fmt.Errorf("decode sign_pub: %w", err)
	}
	if len(pubBytes) != ed25519.PublicKeySize {
		return fmt.Errorf("invalid Ed25519 public key length: got %d, want %d", len(pubBytes), ed25519.PublicKeySize)
	}
	sigBytes, err := base64.StdEncoding.DecodeString(sigB64)
	if err != nil {
		return fmt.Errorf("decode signature: %w", err)
	}
	if len(sigBytes) != ed25519.SignatureSize {
		return fmt.Errorf("invalid Ed25519 signature length: got %d, want %d", len(sigBytes), ed25519.SignatureSize)
	}
	if !ed25519.Verify(ed25519.PublicKey(pubBytes), message, sigBytes) {
		return errors.New("invalid Ed25519 signature")
	}
	return nil
}
