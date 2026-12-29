package plugin_access_test

import (
	"context"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/aperturerobotics/starpc/srpc"
	bldr_plugin "github.com/s4wave/spacewave/bldr/plugin"
	plugin_access "github.com/s4wave/spacewave/core/plugin/access"
	"github.com/sirupsen/logrus"
	"github.com/sirupsen/logrus/hooks/test"
)

// ctxStream supplies a context to an invoker without transport overhead.
type ctxStream struct {
	srpc.Stream
	// ctx is the call context returned by Context.
	ctx context.Context
}

// Context returns the test call context.
func (s ctxStream) Context() context.Context { return s.ctx }

// countingInvoker records admitted calls and whether session-gateway approval
// was stamped onto the call context.
type countingInvoker struct {
	// calls counts dispatched invocations.
	calls atomic.Int32
	// gatewayMarked counts invocations with SessionGatewayApprovedFromContext.
	gatewayMarked atomic.Int32
}

// InvokeMethod records the invocation and returns success.
func (c *countingInvoker) InvokeMethod(_, _ string, strm srpc.Stream) (bool, error) {
	c.calls.Add(1)
	if bldr_plugin.SessionGatewayApprovedFromContext(strm.Context()) {
		c.gatewayMarked.Add(1)
	}
	return true, nil
}

// staticGrant grants Space Secrets and session-gateway approval to one plugin
// in one Space.
type staticGrant struct {
	// secretSpace is the Space ID granted Secret access.
	secretSpace string
	// secretPlugin is the plugin ID granted Secret access.
	secretPlugin string
	// gatewaySpace is the Space ID granted session-gateway access.
	gatewaySpace string
	// gatewayPlugin is the plugin ID granted session-gateway access.
	gatewayPlugin string
}

// PermitsSecretPlugin reports whether pluginID holds the Space Secret grant.
func (g staticGrant) PermitsSecretPlugin(spaceID, pluginID string) bool {
	return spaceID == g.secretSpace && pluginID == g.secretPlugin
}

// PermitsSessionGatewayPlugin reports whether pluginID holds the gateway grant.
func (g staticGrant) PermitsSessionGatewayPlugin(spaceID, pluginID string) bool {
	return spaceID == g.gatewaySpace && pluginID == g.gatewayPlugin
}

// TestDefaultModeFailsClosed verifies that only explicit "log" or "log-only"
// selects ModeLogOnly, and unset or unrecognized values fail closed.
func TestDefaultModeFailsClosed(t *testing.T) {
	// Check every valid and invalid environment variable value.
	cases := []struct {
		raw  string
		want plugin_access.Mode
	}{
		{"", plugin_access.ModeEnforce},
		{"enforce", plugin_access.ModeEnforce},
		{"ENFORCE", plugin_access.ModeEnforce},
		{"off", plugin_access.ModeEnforce},
		{"true", plugin_access.ModeEnforce},
		{"allow", plugin_access.ModeEnforce},
		{"log", plugin_access.ModeLogOnly},
		{"log-only", plugin_access.ModeLogOnly},
		{"  LOG-ONLY  ", plugin_access.ModeLogOnly},
	}
	for _, tc := range cases {
		t.Setenv(plugin_access.UnlistedServiceModeEnv, tc.raw)
		if got := plugin_access.DefaultMode(); got != tc.want {
			t.Errorf("DefaultMode(%q) = %v, want %v", tc.raw, got, tc.want)
		}
	}
}

// TestUnlistedServiceEnforceAndLogOnlyMode checks that unlisted services are
// refused by default, logged and admitted only in ModeLogOnly, while known
// host-only methods and unlisted methods on known services stay refused even
// in ModeLogOnly.
func TestUnlistedServiceEnforceAndLogOnlyMode(t *testing.T) {
	// Invoke an unlisted service in default enforce mode and require refusal + log.
	logger, hook := test.NewNullLogger()
	le := logrus.NewEntry(logger)
	sink := &countingInvoker{}
	t.Setenv(plugin_access.UnlistedServiceModeEnv, "")

	caller := &bldr_plugin.PluginCaller{
		PluginId:   "third-party",
		BindingKey: "space/local/acct1/space-42",
	}
	strm := ctxStream{ctx: bldr_plugin.WithPluginCaller(t.Context(), caller)}
	inv := plugin_access.NewFilter(le, nil)(sink)

	handled, err := inv.InvokeMethod("custom.plugin.UnlistedService", "DoThing", strm)
	if !handled || err == nil || !strings.Contains(err.Error(), plugin_access.ErrPluginCallerDenied.Error()) {
		t.Fatalf("enforce unlisted service: handled=%v err=%v, want refusal", handled, err)
	}
	if sink.calls.Load() != 0 {
		t.Fatalf("enforce mode dispatched %d unlisted calls, want 0", sink.calls.Load())
	}
	last := hook.LastEntry()
	if last == nil {
		t.Fatal("expected structured refusal log entry")
	}
	if last.Data["service"] != "custom.plugin.UnlistedService" ||
		last.Data["rpc-method"] != "DoThing" ||
		last.Data["plugin-id"] != "third-party" ||
		last.Data["space-id"] != "space-42" ||
		last.Data["action"] != "refuse" ||
		last.Data["mode"] != "enforce" {
		t.Fatalf("unexpected enforce log fields: %v", last.Data)
	}

	// Switch the runtime env var to log-only and verify structured would-be refusal.
	hook.Reset()
	t.Setenv(plugin_access.UnlistedServiceModeEnv, "log-only")
	handled, err = inv.InvokeMethod("custom.plugin.UnlistedService", "DoThing", strm)
	if !handled || err != nil {
		t.Fatalf("log-only unlisted service: handled=%v err=%v, want admitted", handled, err)
	}
	if sink.calls.Load() != 1 {
		t.Fatalf("log-only mode dispatched %d calls, want 1", sink.calls.Load())
	}
	last = hook.LastEntry()
	if last == nil || last.Level != logrus.WarnLevel {
		t.Fatalf("expected Warn would-be-refusal log, got %v", last)
	}
	if last.Data["service"] != "custom.plugin.UnlistedService" ||
		last.Data["rpc-method"] != "DoThing" ||
		last.Data["plugin-id"] != "third-party" ||
		last.Data["space-id"] != "space-42" ||
		last.Data["action"] != "would-refuse" ||
		last.Data["mode"] != "log-only" {
		t.Fatalf("unexpected log-only fields: %v", last.Data)
	}

	// Known host-only methods and unlisted methods on known services stay refused
	// even when ModeLogOnly is active.
	for _, tc := range []struct {
		serviceID string
		methodID  string
	}{
		{"s4wave.session.SessionResourceService", "DeleteSpace"},
		{"s4wave.session.SessionResourceService", "FutureUnclassifiedMethod"},
		{"s4wave.world.WorldStateResourceService", "FutureUnclassifiedMethod"},
		{plugin_access.QuestionResourceServiceID, "Answer"},
		{plugin_access.QuestionResourceServiceID, "FutureQuestionMutation"},
		{plugin_access.SittingResourceServiceID, "Apply"},
		{plugin_access.SittingResourceServiceID, "FutureSittingMutation"},
	} {
		_, err := inv.InvokeMethod(tc.serviceID, tc.methodID, strm)
		if err == nil || !strings.Contains(err.Error(), plugin_access.ErrPluginCallerDenied.Error()) {
			t.Errorf("log-only %s/%s: err=%v, want refusal", tc.serviceID, tc.methodID, err)
		}
	}
	if sink.calls.Load() != 1 {
		t.Fatalf("refused methods dispatched calls: got %d, want 1", sink.calls.Load())
	}
}

// TestQuestionAndSittingOwnerEngineBoundary verifies the explicit closed-table
// entries for Question and Sitting authority on owner-lent engines.
func TestQuestionAndSittingOwnerEngineBoundary(t *testing.T) {
	// Configure an invoker with default enforce mode.
	le := logrus.NewEntry(logrus.New())
	sink := &countingInvoker{}
	inv := plugin_access.NewFilter(le, nil, plugin_access.WithMode(plugin_access.ModeEnforce))(sink)

	nonHost := ctxStream{ctx: bldr_plugin.WithPluginCaller(t.Context(), &bldr_plugin.PluginCaller{
		PluginId:   "other-plugin",
		BindingKey: "space/local/acct/s1",
	})}
	hostSet := ctxStream{ctx: bldr_plugin.WithPluginCaller(t.Context(), &bldr_plugin.PluginCaller{
		PluginId: "spacewave-app",
		HostSet:  true,
	})}
	directOwner := ctxStream{ctx: t.Context()}

	// Non-host plugins may read and watch Questions.
	for _, methodID := range []string{"ListQuestions", "WatchQuestions"} {
		if _, err := inv.InvokeMethod(plugin_access.QuestionResourceServiceID, methodID, nonHost); err != nil {
			t.Errorf("non-host %s/%s: unexpected error %v", plugin_access.QuestionResourceServiceID, methodID, err)
		}
	}

	// Non-host plugins are refused Question mutations and every Sitting method.
	refused := []plugin_access.MethodKey{
		plugin_access.Method(plugin_access.QuestionResourceServiceID, "Answer"),
		plugin_access.Method(plugin_access.QuestionResourceServiceID, "EscalateQuestion"),
		plugin_access.Method(plugin_access.SittingResourceServiceID, "Apply"),
		plugin_access.Method(plugin_access.SittingResourceServiceID, "SetQuietHours"),
		plugin_access.Method(plugin_access.SittingResourceServiceID, "MarkNotWorthIt"),
		plugin_access.Method(plugin_access.SittingResourceServiceID, "SubscribePush"),
		plugin_access.Method(plugin_access.SittingResourceServiceID, "UnsubscribePush"),
	}
	for _, key := range refused {
		policy, ok := plugin_access.Lookup(key.ServiceID, key.MethodID)
		if !ok || policy != plugin_access.PolicyHostOnly {
			t.Fatalf("%s: table lookup = (%v, %v), want (PolicyHostOnly, true)", key, policy, ok)
		}
		if _, err := inv.InvokeMethod(key.ServiceID, key.MethodID, nonHost); err == nil || !strings.Contains(err.Error(), plugin_access.ErrPluginCallerDenied.Error()) {
			t.Errorf("non-host %s: err=%v, want refusal", key, err)
		}
	}

	// Direct owner calls and host-set plugins retain full Question and Sitting access.
	for _, strm := range []srpc.Stream{directOwner, hostSet} {
		for _, key := range refused {
			if _, err := inv.InvokeMethod(key.ServiceID, key.MethodID, strm); err != nil {
				t.Errorf("privileged %s: unexpected error %v", key, err)
			}
		}
	}
}

// TestBoundFilterAndGrantsConcurrent exercises Secret grants, gateway grants,
// bound-filter fallback callers, and concurrent calls under -race.
func TestBoundFilterAndGrantsConcurrent(t *testing.T) {
	// Build a bound filter for a Space plugin with Secret and gateway grants.
	le := logrus.NewEntry(logrus.New())
	grant := staticGrant{
		secretSpace:   "s1",
		secretPlugin:  "glados-core",
		gatewaySpace:  "s1",
		gatewayPlugin: "glados-matrix",
	}
	sink := &countingInvoker{}
	boundCaller := &bldr_plugin.PluginCaller{
		PluginId:   "glados-core",
		BindingKey: "space/local/acct/s1",
	}
	inv := plugin_access.NewBoundFilter(le, boundCaller, grant, plugin_access.WithMode(plugin_access.ModeEnforce))(sink)

	// Streams with no PluginCaller on context inherit the bound caller.
	plain := ctxStream{ctx: t.Context()}
	if _, err := inv.InvokeMethod("s4wave.space.SpaceResourceService", "ReadSecretPayload", plain); err != nil {
		t.Fatalf("bound secret caller refused: %v", err)
	}
	if _, err := inv.InvokeMethod("s4wave.session.SessionResourceService", "CreateSpace", plain); err == nil {
		t.Fatal("bound non-gateway caller admitted CreateSpace")
	}
	if _, err := inv.InvokeMethod(plugin_access.SittingResourceServiceID, "Apply", plain); err == nil {
		t.Fatal("bound non-host caller admitted SittingResourceService/Apply")
	}

	// Streams carrying a gateway-approved caller receive the gateway context mark.
	gwStream := ctxStream{ctx: bldr_plugin.WithPluginCaller(t.Context(), &bldr_plugin.PluginCaller{
		PluginId:   "glados-matrix",
		BindingKey: "space/local/acct/s1",
	})}
	if _, err := inv.InvokeMethod("s4wave.session.SessionResourceService", "CreateSpace", gwStream); err != nil {
		t.Fatalf("gateway caller refused CreateSpace: %v", err)
	}
	if sink.gatewayMarked.Load() != 1 {
		t.Fatalf("gatewayMarked = %d, want 1", sink.gatewayMarked.Load())
	}

	// Run concurrent mixed allowed, refused, and unlisted calls to verify race safety.
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 50 {
				_, _ = inv.InvokeMethod("s4wave.world.WorldStateResourceService", "GetObject", plain)
				_, _ = inv.InvokeMethod(plugin_access.QuestionResourceServiceID, "Answer", plain)
				_, _ = inv.InvokeMethod("unlisted.Service", "Call", plain)
				_, _ = inv.InvokeMethod("s4wave.session.SessionResourceService", "CreateSpace", gwStream)
			}
		})
	}
	wg.Wait()
}

// TestEmptyServiceOrMethodIDAlwaysRefused proves that wildcard empty serviceID
// or empty methodID calls are unconditionally refused in both ModeEnforce and
// ModeLogOnly so StarPC wildcard mux dispatch cannot bypass known-service rules.
func TestEmptyServiceOrMethodIDAlwaysRefused(t *testing.T) {
	// Exercise both enforce and log-only modes with a non-host caller.
	logger, hook := test.NewNullLogger()
	le := logrus.NewEntry(logger)
	caller := &bldr_plugin.PluginCaller{
		PluginId:   "third-party",
		BindingKey: "space/local/acct1/space-42",
	}
	strm := ctxStream{ctx: bldr_plugin.WithPluginCaller(t.Context(), caller)}
	cases := []struct {
		serviceID string
		methodID  string
	}{
		{"", "DeleteSpace"},
		{"", "SetPluginApproval"},
		{"", "CreateSecret"},
		{"", "Answer"},
		{"", "Apply"},
		{"", ""},
		{"s4wave.world.WorldStateResourceService", ""},
		{"s4wave.session.SessionResourceService", ""},
	}
	for _, envVal := range []string{"", "log-only"} {
		t.Setenv(plugin_access.UnlistedServiceModeEnv, envVal)
		sink := &countingInvoker{}
		inv := plugin_access.NewFilter(le, nil)(sink)
		for _, tc := range cases {
			hook.Reset()
			handled, err := inv.InvokeMethod(tc.serviceID, tc.methodID, strm)
			if !handled || err == nil || !strings.Contains(err.Error(), plugin_access.ErrPluginCallerDenied.Error()) {
				t.Errorf("env=%q (%q, %q): handled=%v err=%v, want refusal", envVal, tc.serviceID, tc.methodID, handled, err)
			}
			last := hook.LastEntry()
			if last == nil || last.Data["policy"] != "invalid-method" || last.Data["action"] != "refuse" {
				t.Errorf("env=%q (%q, %q): unexpected log entry %v", envVal, tc.serviceID, tc.methodID, last)
			}
		}
		if got := sink.calls.Load(); got != 0 {
			t.Fatalf("env=%q: empty service/method dispatched %d calls, want 0", envVal, got)
		}
	}
}
