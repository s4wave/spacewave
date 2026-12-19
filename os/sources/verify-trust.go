package os_sources

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/pkg/errors"
	"golang.org/x/crypto/blake2b"
)

// TrustVerifier verifies detached or clearsigned repository metadata and
// package signatures against pinned public keys.
type TrustVerifier interface {
	// VerifyDetached verifies sig over payload against keys and returns the
	// verified key ID and scheme name, failing closed on any verification error.
	VerifyDetached(ctx context.Context, payload, sig []byte, keys []KeyringPin) (string, string, error)
	// VerifyClearsigned verifies an OpenPGP clearsigned document (such as Debian
	// InRelease) against keys and returns the verified payload, key ID, and scheme.
	VerifyClearsigned(ctx context.Context, signedDoc []byte, keys []KeyringPin) ([]byte, string, error)
}

// CompositeTrustVerifier verifies Ed25519 signatures in pure Go and OpenPGP
// signatures via an isolated gpgv/gpg subprocess using a disposable GNUPGHOME
// containing ONLY the pinned keyring (never reading host ~/.gnupg).
type CompositeTrustVerifier struct {
	// GPGVPath optionally overrides the gpgv binary path.
	GPGVPath string
	// GPGPath optionally overrides the gpg binary path used for keyring import.
	GPGPath string
}

// NewCompositeTrustVerifier constructs a fail-closed TrustVerifier supporting
// pure-Go Ed25519 and isolated-keyring OpenPGP verification.
func NewCompositeTrustVerifier() *CompositeTrustVerifier {
	return &CompositeTrustVerifier{}
}

// VerifyDetached checks sig against payload using pinned Ed25519 or OpenPGP keys.
func (v *CompositeTrustVerifier) VerifyDetached(
	ctx context.Context,
	payload, sig []byte,
	keys []KeyringPin,
) (string, string, error) {
	// Fail closed immediately when signature or trusted keys are missing.
	if len(sig) == 0 {
		return "", "", errors.Wrap(ErrUntrustedSignature, "detached signature is empty")
	}
	if len(keys) == 0 {
		return "", "", errors.Wrap(ErrUntrustedSignature, "no trusted keyring pins configured")
	}

	// Try pinned Ed25519 keys first in pure Go.
	var openPGPKeys []KeyringPin
	for _, k := range keys {
		switch strings.ToLower(strings.TrimSpace(k.Format)) {
		case "ed25519":
			if len(k.PublicKey) == ed25519.PublicKeySize && len(sig) == ed25519.SignatureSize {
				if ed25519.Verify(ed25519.PublicKey(k.PublicKey), payload, sig) {
					return k.KeyID, "ed25519", nil
				}
			}
		case "openpgp", "pgp", "gpg":
			openPGPKeys = append(openPGPKeys, k)
		}
	}

	// Verify OpenPGP detached signatures via isolated gpgv when OpenPGP keys are pinned.
	if len(openPGPKeys) > 0 {
		keyID, err := v.verifyOpenPGPDetached(ctx, payload, sig, openPGPKeys)
		if err != nil {
			return "", "", err
		}
		return keyID, "openpgp-gpgv", nil
	}
	return "", "", errors.Wrap(ErrUntrustedSignature, "signature did not match any pinned trusted key")
}

// VerifyClearsigned verifies an InRelease-style clearsigned OpenPGP document or
// a Spacewave Ed25519 clearsigned envelope against pinned keys.
func (v *CompositeTrustVerifier) VerifyClearsigned(
	ctx context.Context,
	signedDoc []byte,
	keys []KeyringPin,
) ([]byte, string, error) {
	// Fail closed when the document or pinned keys are absent.
	if len(signedDoc) == 0 {
		return nil, "", errors.Wrap(ErrUntrustedSignature, "clearsigned document is empty")
	}
	if len(keys) == 0 {
		return nil, "", errors.Wrap(ErrUntrustedSignature, "no trusted keyring pins configured")
	}

	// Check for deterministic Ed25519 clearsigned envelope first.
	if payload, sig, ok := splitEd25519Envelope(signedDoc); ok {
		keyID, _, err := v.VerifyDetached(ctx, payload, sig, keys)
		if err != nil {
			return nil, "", err
		}
		return payload, keyID, nil
	}

	// Otherwise verify standard OpenPGP clearsigned InRelease with isolated gpgv.
	var openPGPKeys []KeyringPin
	for _, k := range keys {
		fmtName := strings.ToLower(strings.TrimSpace(k.Format))
		if fmtName == "openpgp" || fmtName == "pgp" || fmtName == "gpg" {
			openPGPKeys = append(openPGPKeys, k)
		}
	}
	if len(openPGPKeys) == 0 {
		return nil, "", errors.Wrap(ErrUntrustedSignature, "clearsigned OpenPGP document requires pinned openpgp keyring")
	}
	return v.verifyOpenPGPClearsigned(ctx, signedDoc, openPGPKeys)
}

// verifyOpenPGPDetached runs gpgv in a disposable directory containing ONLY the
// pinned keyring, never consulting host ~/.gnupg.
func (v *CompositeTrustVerifier) verifyOpenPGPDetached(
	ctx context.Context,
	payload, sig []byte,
	keys []KeyringPin,
) (string, error) {
	// Create an isolated temporary directory and materialize the trusted keyring.
	tmpDir, keyringPath, err := v.buildIsolatedKeyring(ctx, keys)
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(tmpDir) //nolint:errcheck

	// Write payload and signature into tmpDir and run gpgv --status-fd=1.
	dataPath := filepath.Join(tmpDir, "payload")
	sigPath := filepath.Join(tmpDir, "payload.sig")
	if err := os.WriteFile(dataPath, payload, 0o600); err != nil {
		return "", err
	}
	if err := os.WriteFile(sigPath, sig, 0o600); err != nil {
		return "", err
	}
	return v.runGPGV(ctx, tmpDir, keyringPath, sigPath, dataPath)
}

// verifyOpenPGPClearsigned verifies a clearsigned OpenPGP document using gpgv
// with an isolated keyring and extracts the verified inner payload.
func (v *CompositeTrustVerifier) verifyOpenPGPClearsigned(
	ctx context.Context,
	signedDoc []byte,
	keys []KeyringPin,
) ([]byte, string, error) {
	// Build disposable keyring and write clearsigned document.
	tmpDir, keyringPath, err := v.buildIsolatedKeyring(ctx, keys)
	if err != nil {
		return nil, "", err
	}
	defer os.RemoveAll(tmpDir) //nolint:errcheck
	docPath := filepath.Join(tmpDir, "InRelease")
	if err := os.WriteFile(docPath, signedDoc, 0o600); err != nil {
		return nil, "", err
	}

	// Verify with gpgv and unwrap the clearsigned text body.
	keyID, err := v.runGPGV(ctx, tmpDir, keyringPath, docPath, "")
	if err != nil {
		return nil, "", err
	}
	payload, ok := UnwrapPGPClearsign(signedDoc)
	if !ok {
		return nil, "", errors.Wrap(ErrUntrustedSignature, "malformed OpenPGP clearsigned wrapper")
	}
	return payload, keyID, nil
}

// buildIsolatedKeyring converts pinned OpenPGP public keys (armored or binary)
// into a disposable binary keyring file inside a fresh temp dir.
func (v *CompositeTrustVerifier) buildIsolatedKeyring(ctx context.Context, keys []KeyringPin) (string, string, error) {
	// Create a private temporary GNUPGHOME directory with mode 0700.
	tmpDir, err := os.MkdirTemp("", "os-sources-gpg-*")
	if err != nil {
		return "", "", err
	}
	if err := os.Chmod(tmpDir, 0o700); err != nil {
		_ = os.RemoveAll(tmpDir)
		return "", "", err
	}
	keyringPath := filepath.Join(tmpDir, "trusted.gpg")

	// Import armored keys with gpg --dearmor or copy raw binary keyrings directly.
	var combined []byte
	for _, k := range keys {
		if len(k.PublicKey) == 0 {
			continue
		}
		if bytes.Contains(k.PublicKey, []byte("-----BEGIN PGP PUBLIC KEY BLOCK-----")) {
			gpgBin := v.GPGPath
			if gpgBin == "" {
				gpgBin = "gpg"
			}
			cmd := exec.CommandContext(ctx, gpgBin, "--batch", "--no-default-keyring", "--homedir", tmpDir, "--dearmor")
			cmd.Stdin = bytes.NewReader(k.PublicKey)
			out, dErr := cmd.Output()
			if dErr != nil {
				_ = os.RemoveAll(tmpDir)
				return "", "", errors.Wrapf(ErrUntrustedSignature, "dearmor pinned OpenPGP key %s: %v", k.KeyID, dErr)
			}
			combined = append(combined, out...)
		} else {
			combined = append(combined, k.PublicKey...)
		}
	}
	if len(combined) == 0 {
		_ = os.RemoveAll(tmpDir)
		return "", "", errors.Wrap(ErrUntrustedSignature, "pinned OpenPGP keyring is empty")
	}
	if err := os.WriteFile(keyringPath, combined, 0o600); err != nil {
		_ = os.RemoveAll(tmpDir)
		return "", "", err
	}
	return tmpDir, keyringPath, nil
}

// runGPGV executes gpgv against an isolated keyring and requires VALIDSIG in
// status output before returning the verified fingerprint.
func (v *CompositeTrustVerifier) runGPGV(ctx context.Context, tmpDir, keyringPath, sigPath, dataPath string) (string, error) {
	// Build gpgv arguments with --status-fd=1 and isolated keyring.
	gpgvBin := v.GPGVPath
	if gpgvBin == "" {
		gpgvBin = "gpgv"
	}
	args := []string{"--status-fd", "1", "--keyring", keyringPath, sigPath}
	if dataPath != "" {
		args = append(args, dataPath)
	}
	cmd := exec.CommandContext(ctx, gpgvBin, args...)
	cmd.Env = []string{"GNUPGHOME=" + tmpDir, "LC_ALL=C", "PATH=/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin"}
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", errors.Wrapf(ErrUntrustedSignature, "gpgv verification failed: %v (%s)", err, strings.TrimSpace(string(out)))
	}

	// Require explicit VALIDSIG status line to confirm cryptographic validity.
	for _, line := range strings.Split(string(out), "\n") {
		if strings.HasPrefix(line, "[GNUPG:] VALIDSIG ") {
			fields := strings.Fields(line)
			if len(fields) >= 3 {
				return fields[2], nil
			}
		}
	}
	return "", errors.Wrap(ErrUntrustedSignature, "gpgv succeeded without VALIDSIG status")
}

// UnwrapPGPClearsign extracts the signed body from an OpenPGP clearsigned
// message (reversing RFC 4880 dash-escaping).
func UnwrapPGPClearsign(doc []byte) ([]byte, bool) {
	// Locate the clearsigned header and blank separator line before the body.
	text := strings.ReplaceAll(string(doc), "\r\n", "\n")
	header := "-----BEGIN PGP SIGNED MESSAGE-----\n"
	idx := strings.Index(text, header)
	if idx < 0 {
		return nil, false
	}
	rest := text[idx+len(header):]

	// Split the clearsigned body from the detached signature block.
	sep := strings.Index(rest, "\n\n")
	if sep < 0 {
		return nil, false
	}
	bodyAndSig := rest[sep+2:]
	sigIdx := strings.Index(bodyAndSig, "\n-----BEGIN PGP SIGNATURE-----")
	if sigIdx < 0 {
		return nil, false
	}

	// Reverse RFC 4880 "- " dash escaping on body lines.
	rawLines := strings.Split(bodyAndSig[:sigIdx], "\n")
	for i, l := range rawLines {
		rawLines[i] = strings.TrimPrefix(l, "- ")
	}
	return []byte(strings.Join(rawLines, "\n") + "\n"), true
}

// SignEd25519Envelope wraps payload with a deterministic Spacewave Ed25519
// clearsigned envelope for reproducible tests and Ed25519-signed snapshots.
func SignEd25519Envelope(payload []byte, priv ed25519.PrivateKey) []byte {
	// Sign payload and write the framed header and body bytes.
	sig := ed25519.Sign(priv, payload)
	var buf bytes.Buffer
	buf.WriteString("-----BEGIN SPACEWAVE ED25519 SIGNED-----\n")
	buf.Write(payload)
	if len(payload) > 0 && payload[len(payload)-1] != '\n' {
		buf.WriteByte('\n')
	}

	// Append the hex-encoded Ed25519 signature trailer.
	buf.WriteString("-----BEGIN SPACEWAVE ED25519 SIGNATURE-----\n")
	buf.WriteString(hex.EncodeToString(sig))
	buf.WriteString("\n-----END SPACEWAVE ED25519 SIGNATURE-----\n")
	return buf.Bytes()
}

// splitEd25519Envelope unpacks an Ed25519 envelope produced by SignEd25519Envelope.
func splitEd25519Envelope(doc []byte) ([]byte, []byte, bool) {
	// Verify the leading signed-body header and locate the signature divider.
	const head = "-----BEGIN SPACEWAVE ED25519 SIGNED-----\n"
	const mid = "-----BEGIN SPACEWAVE ED25519 SIGNATURE-----\n"
	const tail = "\n-----END SPACEWAVE ED25519 SIGNATURE-----"
	s := string(doc)
	if !strings.HasPrefix(s, head) {
		return nil, nil, false
	}
	rest := s[len(head):]
	mIdx := strings.Index(rest, mid)
	if mIdx < 0 {
		return nil, nil, false
	}

	// Extract the payload and decode the hex signature before the trailer.
	payload := []byte(rest[:mIdx])
	sigPart := rest[mIdx+len(mid):]
	tIdx := strings.Index(sigPart, tail)
	if tIdx < 0 {
		return nil, nil, false
	}
	sig, err := hex.DecodeString(strings.TrimSpace(sigPart[:tIdx]))
	if err != nil {
		return nil, nil, false
	}
	return payload, sig, true
}

// VerifyDigestSHA256 verifies data against an expected lowercase hex SHA-256 digest.
func VerifyDigestSHA256(label string, data []byte, expectedHex string) (string, error) {
	// Hash data and compare against the required SHA-256 pin.
	sum := sha256.Sum256(data)
	actual := hex.EncodeToString(sum[:])
	want := strings.ToLower(strings.TrimSpace(expectedHex))
	if want == "" {
		return "", errors.Wrapf(ErrInvalidPin, "%s missing required SHA-256 pin", label)
	}
	if actual != want {
		return actual, errors.Wrapf(ErrDigestMismatch, "%s SHA-256 mismatch: got %s want %s", label, actual, want)
	}
	return actual, nil
}

// VerifyDigestSHA512 verifies data against an expected lowercase hex SHA-512 digest.
func VerifyDigestSHA512(label string, data []byte, expectedHex string) (string, error) {
	// Hash data and compare against the required SHA-512 pin.
	sum := sha512.Sum512(data)
	actual := hex.EncodeToString(sum[:])
	want := strings.ToLower(strings.TrimSpace(expectedHex))
	if want == "" {
		return "", errors.Wrapf(ErrInvalidPin, "%s missing required SHA-512 pin", label)
	}
	if actual != want {
		return actual, errors.Wrapf(ErrDigestMismatch, "%s SHA-512 mismatch: got %s want %s", label, actual, want)
	}
	return actual, nil
}

// VerifyDigestBLAKE2b512 verifies data against an expected hex BLAKE2b-512 digest
// (used in Gentoo Portage Manifest files).
func VerifyDigestBLAKE2b512(label string, data []byte, expectedHex string) (string, error) {
	// Hash data and compare against the required BLAKE2b-512 pin.
	sum := blake2b.Sum512(data)
	actual := hex.EncodeToString(sum[:])
	want := strings.ToLower(strings.TrimSpace(expectedHex))
	if want == "" {
		return "", errors.Wrapf(ErrInvalidPin, "%s missing required BLAKE2b-512 pin", label)
	}
	if actual != want {
		return actual, errors.Wrapf(ErrDigestMismatch, "%s BLAKE2b-512 mismatch: got %s want %s", label, actual, want)
	}
	return actual, nil
}

var _ TrustVerifier = (*CompositeTrustVerifier)(nil)
