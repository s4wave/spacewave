//go:build !js

package spacewave_cli

import (
	"errors"
	"testing"
)

// TestStorageWizardR2URLAutoFillAndBackNavigation verifies that pasting a full
// Cloudflare R2 S3 API URL auto-extracts endpoint and bucket, going back lets
// the user edit a previous answer, and Ctrl+C cancels cleanly.
func TestStorageWizardR2URLAutoFillAndBackNavigation(t *testing.T) {
	// Ensure AWS env vars do not skip interactive credential entry.
	t.Setenv("AWS_ACCESS_KEY_ID", "")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "")

	// Walk through the wizard with a pasted R2 S3 API URL.
	st := newStorageWizardState()
	feed := func(seq string) bool {
		t.Helper()
		done, err := handleWizardInput(st, []byte(seq))
		if err != nil {
			t.Fatalf("unexpected error on %q: %v", seq, err)
		}
		return done
	}

	// Preset 0 is Cloudflare R2 -> Enter, then paste full R2 URL with trailing newline.
	feed("\r")
	feed("https://e6ca4eebf65a291a58490fa9b34d3ae6.r2.cloudflarestorage.com/cjs-spacewave\n")
	if st.step != stepEndpoint {
		t.Fatalf("expected multi-byte paste with newline to stay on stepEndpoint, got %v", st.step)
	}
	feed("\r")
	if st.bucket != "cjs-spacewave" {
		t.Fatalf("expected auto-filled bucket cjs-spacewave, got %q", st.bucket)
	}

	// Accept bucket, then test going back with Escape to edit bucket.
	feed("\r")
	if st.step != stepName || st.name != "cjs-spacewave" {
		t.Fatalf("expected stepName with suggested name, got step=%v name=%q", st.step, st.name)
	}
	feed("\x1b") // Esc goes back to stepBucket
	if st.step != stepBucket {
		t.Fatalf("expected stepBucket after Esc, got %v", st.step)
	}
	feed("\r")    // back to stepName
	feed("\x15")  // Ctrl+U clears suggested name
	feed("my-r2") // backend name
	feed("\r")
	feed("prod/") // prefix
	feed("\r")
	feed("https://cdn.example.com") // public URL
	feed("\r")
	feed("y\r")         // default=yes
	feed("AKIAEXAMPLE") // access key
	feed("\r")
	feed("secret-value") // secret key
	feed("\r")
	if st.step != stepConfirm {
		t.Fatalf("expected stepConfirm, got %v", st.step)
	}
	if !feed("\r") {
		t.Fatal("expected confirm Enter to finish wizard")
	}

	// Verify the built S3Location and credentials.
	res, err := st.buildResult()
	if err != nil {
		t.Fatalf("buildResult: %v", err)
	}
	if res.name != "my-r2" {
		t.Fatalf("name = %q, want my-r2", res.name)
	}
	if res.location.GetEndpoint() != "e6ca4eebf65a291a58490fa9b34d3ae6.r2.cloudflarestorage.com" {
		t.Fatalf("endpoint = %q", res.location.GetEndpoint())
	}
	if res.location.GetBucket() != "cjs-spacewave" || res.location.GetRegion() != "auto" {
		t.Fatalf("unexpected bucket/region: %+v", res.location)
	}
	if res.location.GetPublicUrl() != "https://cdn.example.com" || !res.setDefault {
		t.Fatalf("unexpected public_url/default: %+v default=%v", res.location, res.setDefault)
	}
	if res.creds.GetAccessKeyId() != "AKIAEXAMPLE" || res.creds.GetSecretAccessKey() != "secret-value" {
		t.Fatalf("unexpected creds: %+v", res.creds)
	}

	// Verify Ctrl+C cancels cleanly at any step.
	_, err = handleWizardInput(newStorageWizardState(), []byte{0x03})
	if !errors.Is(err, errWizardCancelled) {
		t.Fatalf("expected errWizardCancelled on Ctrl+C, got %v", err)
	}
}
