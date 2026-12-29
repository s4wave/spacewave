//go:build !js

package camera_test

import (
	"context"
	"strings"
	"testing"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/controller"
	"github.com/s4wave/spacewave/media/camera"
	"github.com/s4wave/spacewave/media/track"
	"github.com/sirupsen/logrus"
)

// TestConfigValidateFrameKeyEngineID checks that Config.Validate accepts only
// well-formed Space world engine IDs whose final segment matches SpaceId and
// rejects malformed segments, extra slashes, dot segments, and control bytes.
func TestConfigValidateFrameKeyEngineID(t *testing.T) {
	// Verify valid configurations with and without a Space frame key engine.
	const spaceID = "01m53bk6w4stp0d9mb0rp6kd7x"
	validCases := []struct {
		name string
		cfg  *camera.Config
	}{
		{
			name: "unencrypted camera",
			cfg:  &camera.Config{ProtocolId: "test/camera/1"},
		},
		{
			name: "valid space engine id",
			cfg: &camera.Config{
				ProtocolId:       "test/camera/1",
				SpaceId:          spaceID,
				FrameKeyEngineId: "space/local/acct/" + spaceID,
			},
		},
	}
	for _, tc := range validCases {
		if err := tc.cfg.Validate(); err != nil {
			t.Errorf("%s: Validate() = %v, want nil", tc.name, err)
		}
	}

	// Reject malformed, mismatched, traversal, and control-byte engine IDs.
	invalidCases := []struct {
		name     string
		spaceID  string
		engineID string
	}{
		{name: "wrong prefix", spaceID: spaceID, engineID: "other/local/acct/" + spaceID},
		{name: "too few segments", spaceID: spaceID, engineID: "space/acct/" + spaceID},
		{name: "too many segments", spaceID: spaceID, engineID: "space/local/acct/extra/" + spaceID},
		{name: "empty provider segment", spaceID: spaceID, engineID: "space//acct/" + spaceID},
		{name: "empty account segment", spaceID: spaceID, engineID: "space/local//" + spaceID},
		{name: "empty space segment", spaceID: "", engineID: "space/local/acct/"},
		{name: "dot provider segment", spaceID: spaceID, engineID: "space/./acct/" + spaceID},
		{name: "dotdot account segment", spaceID: spaceID, engineID: "space/local/../" + spaceID},
		{name: "dotdot space segment", spaceID: "..", engineID: "space/local/acct/.."},
		{name: "mismatched space id", spaceID: spaceID, engineID: "space/local/acct/other-space"},
		{name: "newline control byte", spaceID: spaceID, engineID: "space/local/acct/" + spaceID + "\n"},
		{name: "nul control byte", spaceID: spaceID, engineID: "space/local\x00/acct/" + spaceID},
		{name: "tab control byte", spaceID: spaceID, engineID: "space/local/acct\t/" + spaceID},
		{name: "del control byte", spaceID: spaceID, engineID: "space/local/acct/" + spaceID + "\x7f"},
	}
	for _, tc := range invalidCases {
		cfg := &camera.Config{
			ProtocolId:       "test/camera/1",
			SpaceId:          tc.spaceID,
			FrameKeyEngineId: tc.engineID,
		}
		if err := cfg.Validate(); err == nil {
			t.Errorf("%s (%q): Validate() = nil, want error", tc.name, tc.engineID)
		}
	}
}

// TestFactoryFailsClosedWithoutKeyProvider verifies that a camera configured
// with FrameKeyEngineId refuses to serve plaintext frames when no key mounter
// is configured or when the key mounter returns a nil key provider.
func TestFactoryFailsClosedWithoutKeyProvider(t *testing.T) {
	// Build a valid encrypted camera config targeting a Space key engine.
	const spaceID = "01m53bk6w4stp0d9mb0rp6kd7x"
	cfg := &camera.Config{
		ProtocolId:       "test/camera/1",
		SpaceId:          spaceID,
		FrameKeyEngineId: "space/local/acct/" + spaceID,
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("Validate() = %v, want nil", err)
	}
	opts := controller.ConstructOpts{Logger: logrus.NewEntry(logrus.New())}

	// Fail closed when the factory has no Space key mounter configured.
	ctrlNoMounter, err := camera.NewFactory(nil).Construct(t.Context(), cfg, opts)
	if err != nil {
		t.Fatalf("Construct(no mounter) = %v, want nil", err)
	}
	if err := ctrlNoMounter.Execute(t.Context()); err == nil || !strings.Contains(err.Error(), "no space key mounter") {
		t.Fatalf("Execute(no mounter) = %v, want no space key mounter error", err)
	}

	// Fail closed and release resources when the mounter returns a nil key provider.
	released := false
	nilMounter := func(_ context.Context, _ bus.Bus, _ string) (string, track.KeyProvider, func(), error) {
		return spaceID, nil, func() { released = true }, nil
	}
	ctrlNilRing, err := camera.NewFactory(nil, camera.WithKeyMounter(nilMounter)).Construct(t.Context(), cfg, opts)
	if err != nil {
		t.Fatalf("Construct(nil ring) = %v, want nil", err)
	}
	if err := ctrlNilRing.Execute(t.Context()); err == nil || !strings.Contains(err.Error(), "nil key provider") {
		t.Fatalf("Execute(nil ring) = %v, want nil key provider error", err)
	}
	if !released {
		t.Fatal("release callback was not called when key mounter returned nil key provider")
	}
}
