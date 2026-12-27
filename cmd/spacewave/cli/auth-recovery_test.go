//go:build !js

package spacewave_cli

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/aperturerobotics/cli"
	"github.com/aperturerobotics/controllerbus/controller/resolver"
	"github.com/aperturerobotics/starpc/srpc"
	"github.com/pkg/errors"
	auth_password "github.com/s4wave/spacewave/auth/method/password"
	auth_pem "github.com/s4wave/spacewave/auth/method/pem"
	"github.com/s4wave/spacewave/core/provider"
	provider_local "github.com/s4wave/spacewave/core/provider/local"
	resource_account "github.com/s4wave/spacewave/core/resource/account"
	session_pb "github.com/s4wave/spacewave/core/session"
	space_backup "github.com/s4wave/spacewave/core/space/backup"
	db_block "github.com/s4wave/spacewave/db/block"
	db_bucket "github.com/s4wave/spacewave/db/bucket"
	bifrost_crypto "github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/peer"
	s4wave_account "github.com/s4wave/spacewave/sdk/account"
	s4wave_session "github.com/s4wave/spacewave/sdk/session"
	s4wave_world "github.com/s4wave/spacewave/sdk/world"
	"github.com/s4wave/spacewave/testbed"
)

// localAuthRecoveryEnv connects the CLI to a disposable local account over in-process RPC.
type localAuthRecoveryEnv struct {
	accountID string
	sessRef   *session_pb.SessionRef
	acct      s4wave_account.SRPCAccountResourceServiceClient
}

// setupLocalAuthRecoveryEnv creates an account without recovery keys.
func setupLocalAuthRecoveryEnv(t *testing.T) *localAuthRecoveryEnv {
	t.Helper()
	ctx := t.Context()
	tb, err := testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)

	// Register the local provider on the test bus.
	tb.StaticResolver.AddFactory(provider_local.NewFactory(tb.Bus))
	_, provCtrlRef, err := tb.Bus.AddDirective(ctx, resolver.NewLoadControllerWithConfig(&provider_local.Config{
		ProviderId: "local",
		PeerId:     tb.Volume.GetPeerID().String(),
		StorageId:  tb.StorageID,
	}), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(provCtrlRef.Release)
	prov, provRef, err := provider.ExLookupProvider(ctx, tb.Bus, "local", false, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(provRef.Release)

	// Create and access a fresh account.
	localProv := prov.(*provider_local.Provider)
	sessRef, err := localProv.CreateLocalAccountAndSession(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	accountID := sessRef.GetProviderResourceRef().GetProviderAccountId()
	if sessRef.GetProviderResourceRef().GetProviderId() != "local" || accountID == "" {
		t.Fatalf("unexpected local session ref: provider=%q", sessRef.GetProviderResourceRef().GetProviderId())
	}
	accIface, accRel, err := localProv.AccessProviderAccount(ctx, accountID, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(accRel)

	// Serve the real account resource over a local RPC pipe.
	ar := resource_account.NewAccountResource(accIface)
	if ar == nil {
		t.Fatal("failed to construct AccountResource for local account")
	}
	t.Cleanup(ar.Release)
	cc := srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(ar.GetMux())))
	acct := s4wave_account.NewSRPCAccountResourceServiceClient(cc)

	// A display name must not substitute for the account ID when adding a password.
	stream, err := acct.WatchAccountInfo(ctx, &s4wave_account.WatchAccountInfoRequest{})
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Close()
	info, err := stream.Recv()
	if err != nil {
		t.Fatal(err)
	}
	if info.GetEntityId() == accountID || info.GetKeypairCount() != 0 {
		t.Fatal("expected a fresh account with a distinct display name")
	}
	return &localAuthRecoveryEnv{accountID: accountID, sessRef: sessRef, acct: acct}
}

// runAuth replaces only the terminal and the daemon connection.
func (e *localAuthRecoveryEnv) runAuth(t *testing.T, readSecret func(string) (string, error), args ...string) error {
	t.Helper()
	d := newAuthDeps()
	if readSecret == nil {
		readSecret = func(label string) (string, error) { return "", errors.Errorf("unexpected prompt %q", label) }
	}
	d.readSecret = readSecret
	d.withKeyAccount = func(_ *cli.Context, _ string, _ uint32, use keyAccountAction) error {
		return use(nil, &s4wave_session.GetSessionInfoResponse{SessionRef: e.sessRef}, e.acct)
	}
	app := &cli.App{
		Name:     "auth",
		Commands: []*cli.Command{d.newAuthMethodCommand(), d.newAuthBackupCommand()},
	}
	return app.RunContext(t.Context(), append([]string{"auth"}, args...))
}

// watchKeypairs waits for a registered peer or reads the current unlock count.
func watchKeypairs(t *testing.T, acct s4wave_account.SRPCAccountResourceServiceClient, method string) (string, uint32) {
	t.Helper()
	wctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	strm, err := acct.WatchEntityKeypairs(wctx, &s4wave_account.WatchEntityKeypairsRequest{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = strm.Close() }()
	for {
		resp, err := strm.Recv()
		if err != nil {
			t.Fatalf("watch entity keypairs for method %q: %v", method, err)
		}
		if method == "" {
			return "", resp.GetUnlockedCount()
		}
		for _, state := range resp.GetKeypairs() {
			if kp := state.GetKeypair(); kp.GetAuthMethod() == method && kp.GetPeerId() != "" {
				return kp.GetPeerId(), resp.GetUnlockedCount()
			}
		}
	}
}

// sealMinimalBackup uses the registered public key and the local account ID, as the backup pass does.
func sealMinimalBackup(t *testing.T, accountID, peerID string) (*space_backup.Index, *db_block.BlockRef) {
	t.Helper()
	_, pub, err := peer.ParsePeerIDWithPubKey(peerID)
	if err != nil {
		t.Fatal(err)
	}
	rootRef, err := db_block.BuildBlockRef([]byte("root"), nil)
	if err != nil {
		t.Fatal(err)
	}
	snap := &space_backup.Snapshot{World: &s4wave_world.WorldRootSnapshot{RootRef: &db_bucket.ObjectRef{RootRef: rootRef}}}
	sealed, err := space_backup.Seal(snap, accountID, accountID, []bifrost_crypto.PubKey{pub})
	if err != nil {
		t.Fatal(err)
	}
	idx := &space_backup.Index{}
	if err := idx.UnmarshalVT(sealed); err != nil {
		t.Fatal(err)
	}
	return idx, rootRef
}

// TestLocalAccountAuthRecoveryCLI registers each first key and opens a sealed index with it.
func TestLocalAccountAuthRecoveryCLI(t *testing.T) {
	auth_password.LowerScryptCostForTest(t, 10)
	prompts := func(values map[string]string) func(string) (string, error) {
		return func(label string) (string, error) {
			if v, ok := values[label]; ok {
				return v, nil
			}
			return "", errors.Errorf("unexpected secret prompt %q", label)
		}
	}
	t.Run("password", func(t *testing.T) {
		env := setupLocalAuthRecoveryEnv(t)
		const pw1, pw2, wrong = "first-test-pw", "second-test-pw", "wrong-test-pw"
		pwCred := func(pw string) *session_pb.EntityCredential {
			return &session_pb.EntityCredential{Credential: &session_pb.EntityCredential_Password{Password: pw}}
		}
		if err := env.runAuth(t, prompts(map[string]string{"New password": pw1, "Retype New password": pw1}), "method", "add", "password"); err != nil {
			t.Fatalf("add initial password failed: %v", err)
		}
		peerID, _ := watchKeypairs(t, env.acct, auth_password.MethodID)

		// Require the password to unlock the peer the CLI actually registered.
		if _, err := env.acct.UnlockEntityKeypair(t.Context(), &s4wave_account.UnlockEntityKeypairRequest{PeerId: peerID, Credential: pwCred(wrong)}); err == nil {
			t.Fatal("unlock accepted wrong password")
		}
		if _, unlocked := watchKeypairs(t, env.acct, ""); unlocked != 0 {
			t.Fatalf("unlocked count after wrong password = %d, want 0", unlocked)
		}
		if _, err := env.acct.UnlockEntityKeypair(t.Context(), &s4wave_account.UnlockEntityKeypairRequest{PeerId: peerID, Credential: pwCred(pw1)}); err != nil {
			t.Fatalf("unlock with registered password failed: %v", err)
		}

		// Only a registered unlocked key can stand in for an explicit credential.
		if _, unlocked := watchKeypairs(t, env.acct, ""); unlocked != 1 {
			t.Fatalf("unlocked = %d", unlocked)
		}
		info := &s4wave_session.GetSessionInfoResponse{SessionRef: env.sessRef}
		if cred, err := newAuthDeps().keyCredential(t.Context(), nil, info, env.acct, "", true); err != nil || cred != nil {
			t.Fatalf("registered unlocked key was not selected: %v", err)
		}
		if _, err := env.acct.LockEntityKeypair(t.Context(), &s4wave_account.LockEntityKeypairRequest{PeerId: peerID}); err != nil {
			t.Fatalf("lock keypair failed: %v", err)
		}

		// After locking, the new password cannot authorize its own addition.
		if err := env.runAuth(t, prompts(map[string]string{"Account password": wrong, "New password": pw2, "Retype New password": pw2}), "method", "add", "password"); err == nil {
			t.Fatal("add password accepted wrong existing password")
		}
		if keys, err := registeredKeys(t.Context(), env.acct); err != nil || len(keys) != 1 {
			t.Fatalf("after wrong password: %d keys, %v", len(keys), err)
		}
		if err := env.runAuth(t, prompts(map[string]string{"Account password": pw1, "New password": pw2, "Retype New password": pw2}), "method", "add", "password"); err != nil {
			t.Fatalf("add password with correct existing password failed: %v", err)
		}

		// Recover the indexed root without access to the account or session.
		idx, rootRef := sealMinimalBackup(t, env.accountID, peerID)
		if _, err := space_backup.UnsealWithPassword(idx, []byte(wrong)); err == nil {
			t.Fatal("backup unsealed with wrong password")
		}
		if got, err := space_backup.UnsealWithPassword(idx, []byte(pw1)); err != nil || !got.GetWorld().GetRootRef().GetRootRef().EqualVT(rootRef) {
			t.Fatalf("backup unseal with registered password failed: %v", err)
		}
	})
	t.Run("backup_pem", func(t *testing.T) {
		env := setupLocalAuthRecoveryEnv(t)
		dir := t.TempDir()
		pemFile := filepath.Join(dir, "backup.pem")
		if err := env.runAuth(t, nil, "backup", "generate", "--output", pemFile); err != nil {
			t.Fatalf("generate initial backup key failed: %v", err)
		}
		info, err := os.Stat(pemFile)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Fatalf("backup PEM mode = %o, want 0600", info.Mode().Perm())
		}
		pemBytes, err := os.ReadFile(pemFile)
		if err != nil {
			t.Fatal(err)
		}
		peerID, _ := watchKeypairs(t, env.acct, auth_pem.MethodID)

		// Recover the indexed root without access to the account or session.
		idx, rootRef := sealMinimalBackup(t, env.accountID, peerID)
		unrelatedPem, _, err := auth_pem.GenerateBackupKey()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := space_backup.UnsealWithPem(idx, unrelatedPem); err == nil {
			t.Fatal("backup unsealed with unrelated PEM key")
		}
		if got, err := space_backup.UnsealWithPem(idx, pemBytes); err != nil || !got.GetWorld().GetRootRef().GetRootRef().EqualVT(rootRef) {
			t.Fatalf("backup unseal with generated PEM key failed: %v", err)
		}

		// A registered PEM must be supplied when no key is unlocked.
		rejected := filepath.Join(dir, "rejected.pem")
		if err := env.runAuth(t, nil, "backup", "generate", "--output", rejected); err == nil {
			t.Fatal("missing authorization accepted")
		}
		unrelatedFile := filepath.Join(dir, "unrelated.pem")
		if err := os.WriteFile(unrelatedFile, unrelatedPem, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := env.runAuth(t, nil, "backup", "generate", "--pem-file", unrelatedFile, "--output", rejected); err == nil {
			t.Fatal("backup generate accepted unrelated PEM key")
		}
		if _, err := os.Stat(rejected); !os.IsNotExist(err) {
			t.Fatal("refused operation left a file")
		}
		if err := env.runAuth(t, nil, "method", "remove", "--pem-file", unrelatedFile, peerID); err == nil {
			t.Fatal("removed a key with unrelated proof")
		}
		if err := env.runAuth(t, nil, "backup", "generate", "--pem-file", pemFile, "--output", pemFile); err == nil {
			t.Fatal("replaced existing backup key")
		}
		if keys, err := registeredKeys(t.Context(), env.acct); err != nil || len(keys) != 1 {
			t.Fatalf("after refusal: %d keys, %v", len(keys), err)
		}
		if err := env.runAuth(t, nil, "method", "add", "backup", "--pem-file", pemFile, "--output-file", filepath.Join(dir, "rotated.pem")); err != nil {
			t.Fatalf("backup generate with registered PEM key failed: %v", err)
		}
	})
}

// TestAuthFirstKeyScope checks the exception against a real empty key watch.
func TestAuthFirstKeyScope(t *testing.T) {
	// Reuse the same empty snapshot for a local removal and a cloud addition.
	env := setupLocalAuthRecoveryEnv(t)
	d := newAuthDeps()
	info := &s4wave_session.GetSessionInfoResponse{SessionRef: env.sessRef}
	if _, err := d.keyCredential(t.Context(), nil, info, env.acct, "", false); err == nil {
		t.Fatal("removal skipped authorization")
	}
	cloud := info.CloneVT()
	cloud.SessionRef.ProviderResourceRef.ProviderId = "spacewave"
	if _, err := d.keyCredential(t.Context(), nil, cloud, env.acct, "", true); err == nil {
		t.Fatal("cloud addition skipped authorization")
	}

	// An unlocked peer outside the registered set cannot authorize an addition.
	pem, _, err := auth_pem.GenerateBackupKey()
	if err != nil {
		t.Fatal(err)
	}
	_, err = env.acct.UnlockEntityKeypair(t.Context(), &s4wave_account.UnlockEntityKeypairRequest{
		Credential: &session_pb.EntityCredential{Credential: &session_pb.EntityCredential_PemPrivateKey{PemPrivateKey: pem}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.keyCredential(t.Context(), nil, cloud, env.acct, "", true); err == nil {
		t.Fatal("unregistered peer authorized a change")
	}

	// Import a PEM as the first local key and require that key on the next call.
	file := filepath.Join(t.TempDir(), "first.pem")
	first, _, err := auth_pem.GenerateBackupKey()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, first, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := env.runAuth(t, nil, "method", "add", "pem", "--file", file); err != nil {
		t.Fatal(err)
	}
	watchKeypairs(t, env.acct, auth_pem.MethodID)
	if _, err := d.keyCredential(t.Context(), nil, info, env.acct, "", true); err == nil {
		t.Fatal("local addition accepted unregistered unlocked peer")
	}
}
