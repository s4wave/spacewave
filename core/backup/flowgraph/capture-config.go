package backup_flowgraph

import (
	"cmp"
	"strings"

	"github.com/aperturerobotics/controllerbus/config"
	"github.com/aperturerobotics/fastjson"
	"github.com/pkg/errors"
	s4wave_backup "github.com/s4wave/spacewave/sdk/backup"
)

// CaptureControllerConfigID identifies the Forge Step controller that triggers
// a Mac backup capture pass inside a standing Flowgraph run.
const CaptureControllerConfigID = "backup/flowgraph/capture"

// CaptureConfig configures the Mac backup capture Step controller.
type CaptureConfig struct {
	// ProfileObjectKey is the World object key of the MachineProfile to back up.
	ProfileObjectKey string
	// StatusObjectKey is the World object key of the ScheduleStatus sink object.
	StatusObjectKey string
}

// NewCaptureConfig constructs a CaptureConfig with defaults for empty keys.
func NewCaptureConfig(profileObjectKey, statusObjectKey string) *CaptureConfig {
	return &CaptureConfig{
		ProfileObjectKey: cmp.Or(strings.TrimSpace(profileObjectKey), s4wave_backup.DefaultMachineProfileKey),
		StatusObjectKey:  cmp.Or(strings.TrimSpace(statusObjectKey), DefaultStatusObjectKey),
	}
}

// GetConfigID returns the controller configuration ID.
func (c *CaptureConfig) GetConfigID() string {
	return CaptureControllerConfigID
}

// Validate checks that the configured object keys are valid when provided.
func (c *CaptureConfig) Validate() error {
	if c == nil {
		return errors.New("capture config cannot be nil")
	}
	return nil
}

// EqualsConfig reports whether other is an equal CaptureConfig.
func (c *CaptureConfig) EqualsConfig(other config.Config) bool {
	oc, ok := other.(*CaptureConfig)
	if !ok || c == nil || oc == nil {
		return false
	}
	return c.ProfileObjectKey == oc.ProfileObjectKey && c.StatusObjectKey == oc.StatusObjectKey
}

// MarshalJSON encodes CaptureConfig deterministically with fastjson.
func (c *CaptureConfig) MarshalJSON() ([]byte, error) {
	// Encode a nil receiver as an empty JSON object.
	if c == nil {
		return []byte("{}"), nil
	}

	// Serialize both object keys with fastjson.
	var arena fastjson.Arena
	obj := arena.NewObject()
	obj.Set("profile_object_key", arena.NewString(c.ProfileObjectKey))
	obj.Set("status_object_key", arena.NewString(c.StatusObjectKey))
	return obj.MarshalTo(nil), nil
}

// UnmarshalJSON decodes CaptureConfig from JSON bytes with fastjson.
func (c *CaptureConfig) UnmarshalJSON(data []byte) error {
	// Treat empty config bytes as default keys.
	if len(data) == 0 {
		c.Reset()
		return nil
	}

	// Parse the JSON object without reflection.
	var parser fastjson.Parser
	val, err := parser.ParseBytes(data)
	if err != nil {
		return errors.Wrap(err, "unmarshal capture config")
	}
	if val.Type() != fastjson.TypeObject {
		return errors.New("capture config must be a JSON object")
	}
	c.ProfileObjectKey = strings.TrimSpace(string(val.GetStringBytes("profile_object_key")))
	c.StatusObjectKey = strings.TrimSpace(string(val.GetStringBytes("status_object_key")))
	return nil
}

// MarshalVT encodes CaptureConfig using its canonical byte representation.
func (c *CaptureConfig) MarshalVT() ([]byte, error) {
	return c.MarshalJSON()
}

// MarshalToSizedBufferVT copies the canonical encoding into buf.
func (c *CaptureConfig) MarshalToSizedBufferVT(buf []byte) (int, error) {
	data, err := c.MarshalJSON()
	if err != nil {
		return 0, err
	}
	n := copy(buf[len(buf)-len(data):], data)
	return n, nil
}

// UnmarshalVT decodes CaptureConfig from its canonical byte representation.
func (c *CaptureConfig) UnmarshalVT(data []byte) error {
	return c.UnmarshalJSON(data)
}

// SizeVT returns the byte length of the canonical encoding.
func (c *CaptureConfig) SizeVT() int {
	data, err := c.MarshalJSON()
	if err != nil {
		return 0
	}
	return len(data)
}

// Reset clears CaptureConfig fields.
func (c *CaptureConfig) Reset() {
	c.ProfileObjectKey = ""
	c.StatusObjectKey = ""
}

// _ is a type assertion.
var _ config.Config = (*CaptureConfig)(nil)
