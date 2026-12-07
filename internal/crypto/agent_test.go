package crypto

import (
	"encoding/json"
	"testing"
)

func TestAgentKeypairAndSignature(t *testing.T) {
	kp, err := GenerateAgentKeypair()
	if err != nil {
		t.Fatalf("GenerateAgentKeypair: %v", err)
	}
	if len(kp.KID) != 16 {
		t.Fatalf("expected 16-char KID, got %q", kp.KID)
	}

	recomputed, err := ComputeKeyID(kp.EncPub, kp.SignPub)
	if err != nil {
		t.Fatalf("ComputeKeyID: %v", err)
	}
	if recomputed != kp.KID {
		t.Fatalf("KID mismatch: %q != %q", recomputed, kp.KID)
	}

	msg := []byte("agentgate/handoff-sig/v1\n{\"id\":\"hnd_1\"}")
	sig, err := SignEd25519(kp.SignPriv, msg)
	if err != nil {
		t.Fatalf("SignEd25519: %v", err)
	}
	if err := VerifyEd25519(kp.SignPub, msg, sig); err != nil {
		t.Fatalf("VerifyEd25519 failed on valid sig: %v", err)
	}
	if err := VerifyEd25519(kp.SignPub, []byte("tampered"), sig); err == nil {
		t.Fatal("expected VerifyEd25519 to fail on tampered message")
	}

	other, err := GenerateAgentKeypair()
	if err != nil {
		t.Fatalf("GenerateAgentKeypair other: %v", err)
	}
	if err := VerifyEd25519(other.SignPub, msg, sig); err == nil {
		t.Fatal("expected VerifyEd25519 to fail with wrong public key")
	}
}

func TestMultiRecipientEnvelope(t *testing.T) {
	alice, err := GenerateAgentKeypair()
	if err != nil {
		t.Fatalf("alice keygen: %v", err)
	}
	bob, err := GenerateAgentKeypair()
	if err != nil {
		t.Fatalf("bob keygen: %v", err)
	}
	eve, err := GenerateAgentKeypair()
	if err != nil {
		t.Fatalf("eve keygen: %v", err)
	}

	const secret = `{"kind":"handoff","title":"secret plan"}`

	// Recipient-only envelope (no passphrase), targeted to alice and bob.
	env, err := EncryptEnvelopeWithOptions(secret, EnvelopeOptions{
		Recipients: []RecipientTarget{
			{KID: alice.KID, EncPub: alice.EncPub},
			{KID: bob.KID, EncPub: bob.EncPub},
			{KID: bob.KID, EncPub: bob.EncPub}, // duplicate should dedup
		},
	})
	if err != nil {
		t.Fatalf("EncryptEnvelopeWithOptions: %v", err)
	}
	if env.Salt == "" {
		t.Fatal("expected non-empty salt sentinel for server compatibility")
	}
	if env.WrapPass != "" {
		t.Fatal("expected empty wrap_pass for recipient-only envelope")
	}
	if len(env.WrapRecipients) != 2 {
		t.Fatalf("expected 2 deduplicated recipients, got %d", len(env.WrapRecipients))
	}

	// JSON round-trip preserves wrap_recipients and omits wrap_pass/iv_p.
	raw, err := json.Marshal(env)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var decoded Envelope
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}

	// Both alice and bob can decrypt.
	for name, kp := range map[string]AgentKeypair{"alice": alice, "bob": bob} {
		pt, err := DecryptEnvelopeRecipient(decoded, kp.KID, kp.EncPriv)
		if err != nil {
			t.Fatalf("%s decrypt failed: %v", name, err)
		}
		if pt != secret {
			t.Fatalf("%s plaintext mismatch: got %q", name, pt)
		}
	}

	// Eve cannot decrypt (neither by KID nor by brute-trying all wraps).
	if _, err := DecryptEnvelopeRecipient(decoded, eve.KID, eve.EncPriv); err == nil {
		t.Fatal("expected eve decrypt with KID to fail")
	}
	if _, err := DecryptEnvelopeRecipient(decoded, "", eve.EncPriv); err == nil {
		t.Fatal("expected eve decrypt without KID to fail")
	}

	// Passphrase path must fail cleanly on recipient-only envelope.
	if _, err := DecryptEnvelope(decoded, "anypass"); err == nil {
		t.Fatal("expected passphrase decrypt to fail on recipient-only envelope")
	}

	// Domain separation: a RecipientWrap MUST NOT unwrap via RecoverDEK even with the same P-256 key.
	rw := decoded.WrapRecipients[0]
	if _, err := RecoverDEK(RecovWrap{EPK: rw.EPK, IV: rw.IV, CT: rw.CT}, alice.EncPriv); err == nil {
		t.Fatal("expected RecoverDEK to reject recipient-domain wrap")
	}
}

func TestDualWrapEnvelope(t *testing.T) {
	bob, err := GenerateAgentKeypair()
	if err != nil {
		t.Fatalf("bob keygen: %v", err)
	}
	recovPriv, recovPub, err := GenerateRecoveryKey()
	if err != nil {
		t.Fatalf("recovery keygen: %v", err)
	}

	const plaintext = "dual access handoff"
	const pass = "human-review-pass"

	env, err := EncryptEnvelopeWithOptions(plaintext, EnvelopeOptions{
		Passphrase:  pass,
		RecoveryPub: recovPub,
		Recipients:  []RecipientTarget{{KID: bob.KID, EncPub: bob.EncPub}},
	})
	if err != nil {
		t.Fatalf("EncryptEnvelopeWithOptions: %v", err)
	}

	// Human passphrase decrypt works.
	gotPass, err := DecryptEnvelope(env, pass)
	if err != nil || gotPass != plaintext {
		t.Fatalf("passphrase decrypt: got (%q, %v)", gotPass, err)
	}

	// Bob recipient decrypt works.
	gotBob, err := DecryptEnvelopeRecipient(env, bob.KID, bob.EncPriv)
	if err != nil || gotBob != plaintext {
		t.Fatalf("recipient decrypt: got (%q, %v)", gotBob, err)
	}

	// Offline recovery decrypt works.
	dek, err := RecoverDEK(*env.WrapRecov, recovPriv)
	if err != nil {
		t.Fatalf("RecoverDEK: %v", err)
	}
	gotRecov, err := DecryptContentWithDEK(env, dek)
	if err != nil || gotRecov != plaintext {
		t.Fatalf("recovery decrypt: got (%q, %v)", gotRecov, err)
	}
}
