package auth_method_pem

import "testing"

// TestPemMethodRejectsWrongPrivateKey verifies that Authenticate rejects a
// valid PEM private key whose public half does not match PemParameters.
func TestPemMethodRejectsWrongPrivateKey(t *testing.T) {
	// Generate two distinct backup keypairs.
	_, pubA, err := GenerateBackupKey()
	if err != nil {
		t.Fatal(err)
	}
	privB, _, err := GenerateBackupKey()
	if err != nil {
		t.Fatal(err)
	}

	// Authenticate with keypair B's private key against keypair A's parameters.
	method := NewPemMethod()
	params, err := method.UnmarshalParameters(pubA)
	if err != nil {
		t.Fatalf("UnmarshalParameters: %v", err)
	}
	if _, err := method.Authenticate(params, privB); err == nil {
		t.Fatal("Authenticate accepted a private key that does not match the parameter public key")
	}
}

// TestPemParametersRejectsPrivateKey verifies that public PEM parameters refuse
// private-key PEM payloads.
func TestPemParametersRejectsPrivateKey(t *testing.T) {
	// Generate a private PEM key and attempt to load it as public parameters.
	privPem, _, err := GenerateBackupKey()
	if err != nil {
		t.Fatal(err)
	}
	method := NewPemMethod()
	if _, err := method.UnmarshalParameters(privPem); err == nil {
		t.Fatal("UnmarshalParameters accepted a private key PEM")
	}
}
