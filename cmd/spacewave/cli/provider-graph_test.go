//go:build !js

package spacewave_cli

import (
	"bytes"
	"strings"
	"testing"

	"github.com/aperturerobotics/fastjson"
	account_settings "github.com/s4wave/spacewave/core/account/settings"
	provider_pb "github.com/s4wave/spacewave/core/provider"
	provider_graph "github.com/s4wave/spacewave/core/provider/graph"
	provider_local "github.com/s4wave/spacewave/core/provider/local"
	session_pb "github.com/s4wave/spacewave/core/session"
	"github.com/s4wave/spacewave/core/sobject"
)

func TestProviderGraphCommandAndOutput(t *testing.T) {
	// Verify the provider command group registers the read-only graph subcommand.
	cmd := newProviderCommand(nil)
	var foundGraph bool
	for _, sub := range cmd.Subcommands {
		if sub.Name == "graph" {
			foundGraph = true
			break
		}
	}
	if !foundGraph {
		t.Fatal("expected spacewave provider command to register graph subcommand")
	}

	// Build a secret-free local provider snapshot containing a Space on S3 storage.
	settings := &account_settings.AccountSettings{
		DisplayName: "Alice Local",
		Sessions: []*account_settings.AccountSession{
			{PeerId: "peer-sess-1"},
			{PeerId: "peer-sess-revoked", Revoked: true},
		},
		EntityKeypairs: []*session_pb.EntityKeypair{
			{PeerId: "peer-key-1", AuthMethod: "passkey"},
		},
		StorageBackends: []*account_settings.StorageBackend{{
			Id: "s3-main",
			S3: &account_settings.S3Location{
				Endpoint: "https://s3.example.com",
				Bucket:   "alice-bucket",
			},
		}},
		BlockStorePlacements: []*account_settings.BlockStorePlacement{
			{BlockStoreId: "bs-1", StorageBackendId: "s3-main"},
		},
		Catalog: []*account_settings.AccountCatalogEntry{{
			Entry: &sobject.SharedObjectListEntry{
				Ref: &sobject.SharedObjectRef{
					ProviderResourceRef: &provider_pb.ProviderResourceRef{Id: "so-1"},
					BlockStoreId:        "bs-1",
				},
			},
		}},
	}
	snap := provider_local.BuildAccountGraphSnapshot(provider_local.ProviderID, "acct-1", settings)

	// Verify human-readable text output includes all entities and canonical edges.
	var textBuf bytes.Buffer
	if err := writeProviderGraph(&textBuf, snap, ""); err != nil {
		t.Fatalf("writeProviderGraph text: %v", err)
	}
	text := textBuf.String()
	for _, want := range []string{
		"local",
		"acct-1",
		"peer-sess-1",
		"so-1",
		"bs-1",
		"s3",
		provider_graph.PredicateProviderAccount,
		provider_graph.PredicateAccount,
		provider_graph.PredicateOwner,
		provider_graph.PredicateBlockStore,
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("expected text output to contain %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "peer-sess-revoked") {
		t.Fatalf("text output unexpectedly included revoked session:\n%s", text)
	}

	// Verify JSON output parses cleanly with typed entities and edges.
	var jsonBuf bytes.Buffer
	if err := writeProviderGraph(&jsonBuf, snap, "json"); err != nil {
		t.Fatalf("writeProviderGraph json: %v", err)
	}
	parsed, err := fastjson.ParseBytes(jsonBuf.Bytes())
	if err != nil {
		t.Fatalf("fastjson.ParseBytes: %v\n%s", err, jsonBuf.String())
	}
	if string(parsed.GetStringBytes("provider", "providerId")) != "local" ||
		string(parsed.GetStringBytes("provider", "kind")) != "local" {
		t.Fatalf("unexpected provider JSON: %s", jsonBuf.String())
	}
	if len(parsed.GetArray("accounts")) != 1 ||
		len(parsed.GetArray("sessions")) != 1 ||
		len(parsed.GetArray("sharedObjects")) != 1 ||
		len(parsed.GetArray("blockStores")) != 1 {
		t.Fatalf("unexpected entity counts in JSON: %s", jsonBuf.String())
	}
	if len(parsed.GetArray("edges")) < 5 {
		t.Fatalf("expected at least 5 canonical graph edges, got %d", len(parsed.GetArray("edges")))
	}
}
