package s4wave_secret_test

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/controller"
	"github.com/aperturerobotics/controllerbus/directive"
	provider "github.com/s4wave/spacewave/core/provider"
	"github.com/s4wave/spacewave/core/sobject"
	s4wave_secret "github.com/s4wave/spacewave/sdk/secret"
	"github.com/s4wave/spacewave/testbed"
)

// flakyProviderID is the provider whose accounts the tests make reachable or
// not.
const flakyProviderID = "flaky"

// flakyProvider answers AccessProviderAccount for flakyProviderID. An account
// in reachable resolves to a real account of the local provider, an account in
// failing resolves with an error, as a provider that cannot open the account
// does, and any other account gets no resolver, as an unmounted account does.
type flakyProvider struct {
	b       bus.Bus
	failing map[string]struct{}
	// mtx guards reachable.
	mtx       sync.Mutex
	reachable map[string]string
}

// setReachable resolves the flaky account accountID to the local provider's
// account localID.
func (p *flakyProvider) setReachable(accountID, localID string) {
	// Record the mapping under the lock.
	p.mtx.Lock()
	defer p.mtx.Unlock()
	p.reachable[accountID] = localID
}

// lookupReachable returns the local account id behind a flaky account id.
func (p *flakyProvider) lookupReachable(accountID string) (string, bool) {
	// Read the mapping under the lock.
	p.mtx.Lock()
	defer p.mtx.Unlock()
	localID, ok := p.reachable[accountID]
	return localID, ok
}

// HandleDirective resolves AccessProviderAccount for the flaky provider.
func (p *flakyProvider) HandleDirective(_ context.Context, di directive.Instance) ([]directive.Resolver, error) {
	// Answer only account lookups on the flaky provider.
	dir, ok := di.GetDirective().(provider.AccessProviderAccount)
	if !ok || dir.AccessProviderID() != flakyProviderID {
		return nil, nil
	}

	// Fail the lookup of an account that cannot open.
	accountID := dir.AccessProviderAccountID()
	if _, failing := p.failing[accountID]; failing {
		return directive.R(directive.NewFuncResolver(func(context.Context, directive.ResolverHandler) error {
			return errors.New("provider account is offline")
		}), nil)
	}

	// Resolve a reachable account to its real local account, and leave any
	// other account without an answer.
	localID, ok := p.lookupReachable(accountID)
	if !ok {
		return nil, nil
	}
	return directive.R(directive.NewAccessResolver(func(ctx context.Context, _ func()) (provider.AccessProviderAccountValue, func(), error) {
		acc, rel, err := provider.ExAccessProviderAccount(ctx, p.b, "local", localID, false, nil)
		if err != nil || acc == nil {
			return nil, nil, err
		}
		return acc, rel.Release, nil
	}), nil)
}

// GetControllerInfo returns the controller info.
func (*flakyProvider) GetControllerInfo() *controller.Info {
	return controller.NewInfo("test/flaky-provider", controller.MustParseVersion("0.0.1"), "flaky provider")
}

// Execute waits for the controller to be released.
func (*flakyProvider) Execute(ctx context.Context) error {
	<-ctx.Done()
	return ctx.Err()
}

// Close releases the controller.
func (*flakyProvider) Close() error { return nil }

// flakyHeld returns the held accounts naming the flaky provider's account ids.
func flakyHeld(ids ...string) []*provider.ProviderResourceRef {
	held := make([]*provider.ProviderResourceRef, 0, len(ids))
	for _, id := range ids {
		held = append(held, &provider.ProviderResourceRef{ProviderId: flakyProviderID, ProviderAccountId: id})
	}
	return held
}

// retargetSecret creates a Secret at objectKey, copies its payload into each
// of copies, then renames its ref to the
// flaky provider's "creator" account, which resolves to the Secret's real
// account.
func retargetSecret(
	ctx context.Context,
	t *testing.T,
	fp *flakyProvider,
	tb *testbed.Testbed,
	soProvider sobject.SharedObjectProvider,
	objectKey, value string,
	copies ...sobject.SharedObjectProvider,
) *s4wave_secret.Secret {
	t.Helper()

	// Create the Secret in the real account and remove its name.
	secret := createFakeSecret(ctx, t, tb, soProvider, objectKey, value)
	for _, other := range copies {
		copyToAccount(ctx, t, tb, other, secret)
	}
	fp.setReachable("creator", secret.GetRef().GetProviderResourceRef().GetProviderAccountId())
	tx, err := tb.Engine.NewTransaction(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Discard()
	if _, err := tx.DeleteObject(ctx, objectKey); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	// Name the same payload through the flaky provider.
	flaky := secret.CloneVT()
	flaky.Ref.ProviderResourceRef.ProviderId = flakyProviderID
	flaky.Ref.ProviderResourceRef.ProviderAccountId = "creator"
	writeSecret(ctx, t, tb.Engine, objectKey, flaky)
	return flaky
}

// setupFlakyTest starts the Secret testbed and a flaky provider whose
// "creator" account is the Secret account once retargetSecret creates a
// Secret, "member" is a second real account, "offline" fails to open and
// "absent" has no resolver.
func setupFlakyTest(ctx context.Context, t *testing.T) (
	tb *testbed.Testbed,
	fp *flakyProvider,
	soProvider sobject.SharedObjectProvider,
	member sobject.SharedObjectProvider,
	release func(),
) {
	t.Helper()

	// Start the testbed and the second real account.
	tb, soProvider, releaseTb := setupSecretTest(ctx, t)
	member, memberRef, releaseMember := openSecondAccount(ctx, t, tb)

	// Serve the flaky provider over the real accounts.
	fp = &flakyProvider{
		b:         tb.Bus,
		reachable: map[string]string{"member": memberRef.GetProviderAccountId()},
		failing:   map[string]struct{}{"offline": {}},
	}
	relCtrl, err := tb.Bus.AddController(ctx, fp, nil)
	if err != nil {
		releaseMember()
		releaseTb()
		t.Fatal(err)
	}
	return tb, fp, soProvider, member, func() {
		relCtrl()
		releaseMember()
		releaseTb()
	}
}

// TestDeleteSecretToleratesUnavailableHeldAccounts holds a Secret in two real
// accounts beside two unavailable ones, one failing to open and one with no
// provider answer, listed first so they are visited before the real copies.
// The delete must remove both real copies and the name, leave the
// unavailable accounts unopened, and report that other copies may exist.
func TestDeleteSecretToleratesUnavailableHeldAccounts(t *testing.T) {
	// Hold the Secret in the creator and member accounts.
	ctx := t.Context()
	tb, fp, soProvider, member, release := setupFlakyTest(ctx, t)
	defer release()
	secret := retargetSecret(ctx, t, fp, tb, soProvider, "secrets/test/flaky", "fake-value-flaky", member)
	kept := retargetSecret(ctx, t, fp, tb, soProvider, "secrets/test/flaky-kept", "fake-value-flaky-kept")

	// Delete with the unavailable accounts first.
	held := flakyHeld("offline", "absent", "creator", "member")
	res, err := s4wave_secret.DeleteSecret(ctx, tb.Bus, tb.Engine, testSpaceID, "secrets/test/flaky", held)
	if err != nil || res == nil || !res.Found || len(res.Removed) != 2 {
		t.Fatalf("DeleteSecret = %+v, %v; want found, two removed", res, err)
	}
	if !res.OthersMayExist {
		t.Fatal("unavailable held accounts did not set OthersMayExist")
	}

	// Both real copies and the name are gone.
	for _, p := range []sobject.SharedObjectProvider{soProvider, member} {
		if slices.Contains(sharedObjectIDs(ctx, t, p), secret.GetNestedSharedObjectId()) {
			t.Fatal("a reachable copy of the deleted Secret remains")
		}
	}
	if hasObject(ctx, t, tb.Engine, "secrets/test/flaky") {
		t.Fatal("the deleted Secret is still named")
	}

	// Another Secret in the same account is untouched.
	if !slices.Contains(sharedObjectIDs(ctx, t, soProvider), kept.GetNestedSharedObjectId()) {
		t.Fatal("another Secret lost its payload")
	}
	if !hasObject(ctx, t, tb.Engine, "secrets/test/flaky-kept") {
		t.Fatal("another Secret lost its name")
	}
}

// TestDeleteSecretUnavailableAccountSetsOthersMayExist deletes two never
// shared Secrets, one with only the creator's account held and one with an
// unavailable account held as well, and checks that only the second reports
// that other copies may exist.
func TestDeleteSecretUnavailableAccountSetsOthersMayExist(t *testing.T) {
	// Store two never shared Secrets.
	ctx := t.Context()
	tb, fp, soProvider, _, release := setupFlakyTest(ctx, t)
	defer release()
	retargetSecret(ctx, t, fp, tb, soProvider, "secrets/test/reachable", "fake-value-a")
	retargetSecret(ctx, t, fp, tb, soProvider, "secrets/test/unreachable", "fake-value-b")

	// With every held account reachable no other copy is reported.
	res, err := s4wave_secret.DeleteSecret(ctx, tb.Bus, tb.Engine, testSpaceID, "secrets/test/reachable", flakyHeld("creator"))
	if err != nil || !res.Found || len(res.Removed) != 1 || res.OthersMayExist {
		t.Fatalf("reachable DeleteSecret = %+v, %v; want found, one removed, no others", res, err)
	}

	// With an unavailable account held, the delete completes and reports it.
	res, err = s4wave_secret.DeleteSecret(ctx, tb.Bus, tb.Engine, testSpaceID, "secrets/test/unreachable", flakyHeld("creator", "offline"))
	if err != nil || !res.Found || len(res.Removed) != 1 || !res.OthersMayExist {
		t.Fatalf("unreachable DeleteSecret = %+v, %v; want found, one removed, others may exist", res, err)
	}
}

// TestDeleteSecretUnavailableAccountKeepsRefusals checks that an unavailable
// held account does not turn a refusal into a success: a payload of another
// body type is still refused with ErrNotSecretPayload, and a Secret replaced
// between the copies and the name still fails with ErrSecretReplaced.
func TestDeleteSecretUnavailableAccountKeepsRefusals(t *testing.T) {
	// Start the flaky testbed.
	ctx := t.Context()
	tb, fp, soProvider, _, release := setupFlakyTest(ctx, t)
	defer release()

	// Hold a SharedObject of another body type and name it from a forged Secret.
	victimID := "victim-" + sobject.NewSOOperationLocalID()
	victim, err := soProvider.CreateSharedObject(ctx, victimID, &sobject.SharedObjectMeta{BodyType: "space"}, "", "")
	if err != nil {
		t.Fatal(err)
	}
	fp.setReachable("creator", victim.GetProviderResourceRef().GetProviderAccountId())
	forged := victim.CloneVT()
	forged.ProviderResourceRef.ProviderId = flakyProviderID
	forged.ProviderResourceRef.ProviderAccountId = "creator"
	writeSecret(ctx, t, tb.Engine, "secrets/test/forged", &s4wave_secret.Secret{
		NestedSharedObjectId: victimID,
		Ref:                  forged,
	})

	// The delete refuses and removes nothing.
	res, err := s4wave_secret.DeleteSecret(ctx, tb.Bus, tb.Engine, testSpaceID, "secrets/test/forged", flakyHeld("offline", "creator"))
	if !errors.Is(err, s4wave_secret.ErrNotSecretPayload) || res != nil {
		t.Fatalf("forged DeleteSecret = %+v, %v; want nil, ErrNotSecretPayload", res, err)
	}
	if !slices.Contains(sharedObjectIDs(ctx, t, soProvider), victimID) {
		t.Fatal("the refused delete removed a SharedObject that is not a Secret payload")
	}
	if !hasObject(ctx, t, tb.Engine, "secrets/test/forged") {
		t.Fatal("a refused delete removed the Secret's name")
	}

	// Replace the Secret after its accounts are visited, then delete.
	retargetSecret(ctx, t, fp, tb, soProvider, "secrets/test/raced", "fake-value-old")
	_, err = s4wave_secret.DeleteSecretWithHook(ctx, tb.Bus, tb.Engine, testSpaceID, "secrets/test/raced", flakyHeld("offline", "creator"), func(int) error {
		tx, err := tb.Engine.NewTransaction(ctx, true)
		if err != nil {
			return err
		}
		defer tx.Discard()
		if _, err := tx.DeleteObject(ctx, "secrets/test/raced"); err != nil {
			return err
		}
		if err := tx.Commit(ctx); err != nil {
			return err
		}
		createFakeSecret(ctx, t, tb, soProvider, "secrets/test/raced", "fake-value-new")
		return nil
	})
	if !errors.Is(err, s4wave_secret.ErrSecretReplaced) {
		t.Fatalf("raced DeleteSecret error = %v; want ErrSecretReplaced", err)
	}
}
