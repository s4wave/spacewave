package s4wave_sshhost

import (
	"testing"
	"time"

	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/world"
	world_types "github.com/s4wave/spacewave/db/world/types"
	"github.com/s4wave/spacewave/testbed"
)

func TestCreateSshHostOpCreatesTypedHostWithoutCredentialPayload(t *testing.T) {
	// Start a testbed for SSH Host creation.
	ctx := t.Context()
	tb, err := testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tb.Release()

	// Construct an SSH Host creation operation with a Secret reference.
	op := NewCreateSshHostOp(
		"hosts/prod",
		"Prod Host",
		&SshHostEndpoint{Host: "prod.example.com", Username: "deploy"},
		&SshHostCredentialRefs{PrivateKeySecretObjectKey: "secrets/ssh/prod-key"},
		[]*SshHostKeyPin{{
			Algorithm:         "ssh-ed25519",
			Sha256Fingerprint: "SHA256:example",
		}},
		time.Unix(100, 0),
	)

	// Create the SSH Host through the World operation interface.
	if _, _, err := tb.WorldState.ApplyWorldOp(ctx, op, ""); err != nil {
		t.Fatalf("ApplyWorldOp: %v", err)
	}

	// Verify the created World object has the SSH Host type.
	typeID, err := world_types.GetObjectType(ctx, tb.WorldState, "hosts/prod")
	if err != nil {
		t.Fatalf("GetObjectType: %v", err)
	}
	if typeID != SshHostTypeID {
		t.Fatalf("type id = %q, want %q", typeID, SshHostTypeID)
	}

	// Open the created SSH Host state for reading.
	obj, found, err := tb.WorldState.GetObject(ctx, "hosts/prod")
	defer world.ReleaseObjectState(obj)
	if err != nil {
		t.Fatalf("GetObject: %v", err)
	}
	if !found {
		t.Fatal("ssh host object not found")
	}

	// Read the stored SSH Host body.
	var host *SshHost
	_, _, err = world.AccessObjectState(ctx, obj, false, func(bcs *block.Cursor) error {
		var uerr error
		host, uerr = UnmarshalSshHost(ctx, bcs)
		return uerr
	})
	if err != nil {
		t.Fatalf("AccessObjectState: %v", err)
	}

	// Verify the SSH Host has its default port and redacted credential references.
	if host.GetEndpoint().GetPort() != DefaultSshPort {
		t.Fatalf("endpoint port = %d, want %d", host.GetEndpoint().GetPort(), DefaultSshPort)
	}
	if host.GetCredentials().GetPrivateKeySecretObjectKey() != "secrets/ssh/prod-key" {
		t.Fatalf("private key secret ref = %q", host.GetCredentials().GetPrivateKeySecretObjectKey())
	}
	if host.GetCredentials().GetPasswordSecretObjectKey() != "" {
		t.Fatal("ssh host should not contain raw password payload")
	}
}

// TestCreateSshHostOpRejectsControlCharacters requires a host or username with
// a control character to be refused, including one trimming would remove.
func TestCreateSshHostOpRejectsControlCharacters(t *testing.T) {
	for _, tc := range []struct{ name, host, username string }{
		{name: "line break in host", host: "prod\n.example.com", username: "deploy"},
		{name: "trailing line break in host", host: "prod.example.com\n", username: "deploy"},
		{name: "escape in username", host: "prod.example.com", username: "dep\x1bloy"},
		{name: "leading tab in username", host: "prod.example.com", username: "\tdeploy"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			op := NewCreateSshHostOp(
				"ssh-host/prod",
				"Prod",
				&SshHostEndpoint{Host: tc.host, Port: 22, Username: tc.username},
				nil,
				nil,
				time.Unix(10, 0),
			)
			if err := op.Validate(); err == nil {
				t.Fatal("expected a control character to fail validation")
			}
		})
	}
}
