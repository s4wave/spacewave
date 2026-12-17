package s4wave_space_bridge

import (
	"errors"
	"strings"
	"testing"

	device_policy "github.com/s4wave/spacewave/core/device/policy"
)

// TestOpenServiceTargetAndErrorCodes verifies OpenServiceTarget component ID
// round-trip encoding, validation errors, canonical error code extraction, and
// copy-paste CLI hint generation.
func TestOpenServiceTargetAndErrorCodes(t *testing.T) {
	// Round-trip a valid OpenServiceTarget through ComponentID.
	want := &OpenServiceTarget{
		Target: &device_policy.SpaceAddress{
			ProviderId: "spacewave",
			AccountId:  "acct-1",
			SpaceId:    "aperture",
		},
		PluginId:  "glados-core",
		ServiceId: "glados.provider.RemoteProviderProxy",
	}
	got, err := ParseOpenServiceTargetComponentID(want.ComponentID())
	if err != nil {
		t.Fatalf("ParseOpenServiceTargetComponentID: %v", err)
	}
	if !got.EqualVT(want) {
		t.Fatalf("decoded target = %+v, want %+v", got, want)
	}

	// Reject malformed component IDs and missing required fields.
	for _, bad := range []string{
		"!!!not-base64!!!",
		(&OpenServiceTarget{PluginId: "glados-core", ServiceId: "svc"}).ComponentID(),
		(&OpenServiceTarget{Target: want.GetTarget(), ServiceId: "svc"}).ComponentID(),
		(&OpenServiceTarget{Target: want.GetTarget(), PluginId: "glados-core"}).ComponentID(),
	} {
		if _, err := ParseOpenServiceTargetComponentID(bad); err == nil {
			t.Fatalf("expected error for invalid component ID %q", bad)
		}
	}

	// Verify ErrorCode extracts canonical codes from typed and wrapped errors.
	for _, code := range []string{
		ErrCodeUnbridged,
		ErrCodeRevoked,
		ErrCodeTargetUnmounted,
		ErrCodeTargetDenied,
	} {
		if gotCode := ErrorCode(NewError(code, "detail")); gotCode != code {
			t.Fatalf("ErrorCode(NewError(%q)) = %q", code, gotCode)
		}
		if gotCode := ErrorCode(errors.New("rpc error: " + code + ": lost")); gotCode != code {
			t.Fatalf("ErrorCode(string %q) = %q", code, gotCode)
		}
	}

	// Verify BuildGrantCLIHint includes source, target, and non-default plugin with flags before args.
	hint := BuildGrantCLIHint("cjs", "aperture", "quorra-core")
	if !strings.Contains(hint, "spacewave device bridge grant --preset liaison --plugin quorra-core cjs aperture") {
		t.Fatalf("unexpected CLI hint: %q", hint)
	}
}
