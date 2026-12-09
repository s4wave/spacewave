//go:build !js

package spacewave_cli

import (
	"bytes"
	"strings"
	"testing"
)

// TestCollectStorageAddWizardR2 verifies the interactive wizard builds an R2
// storage backend with public URL, default flag, and prompted credentials.
func TestCollectStorageAddWizardR2(t *testing.T) {
	// Ensure AWS env vars do not bypass interactive credential collection.
	t.Setenv("AWS_ACCESS_KEY_ID", "")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "")

	// Feed interactive answers for an R2 backend.
	input := strings.Join([]string{
		"my-r2",
		"r2",
		"acct123",
		"spacewave-blocks",
		"prod/",
		"https://cdn.example.com",
		"y",
		"AKIAEXAMPLE",
	}, "\n") + "\n"
	var out bytes.Buffer
	res, err := collectStorageAddWizard(strings.NewReader(input), &out, func() (string, error) {
		return "secret-value", nil
	})
	if err != nil {
		t.Fatalf("collectStorageAddWizard: %v", err)
	}

	// Verify the resulting location, credentials, and default flag.
	if res.name != "my-r2" {
		t.Fatalf("name = %q, want my-r2", res.name)
	}
	if res.location.GetEndpoint() != "acct123.r2.cloudflarestorage.com" {
		t.Fatalf("endpoint = %q", res.location.GetEndpoint())
	}
	if res.location.GetRegion() != "auto" {
		t.Fatalf("region = %q, want auto", res.location.GetRegion())
	}
	if res.location.GetBucket() != "spacewave-blocks" || res.location.GetObjectPrefix() != "prod/" {
		t.Fatalf("unexpected bucket/prefix: %+v", res.location)
	}
	if res.location.GetPublicUrl() != "https://cdn.example.com" {
		t.Fatalf("public_url = %q", res.location.GetPublicUrl())
	}
	if !res.setDefault {
		t.Fatal("expected setDefault=true")
	}
	if res.creds.GetAccessKeyId() != "AKIAEXAMPLE" || res.creds.GetSecretAccessKey() != "secret-value" {
		t.Fatalf("unexpected creds: %+v", res.creds)
	}
}
