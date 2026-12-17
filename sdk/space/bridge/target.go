package s4wave_space_bridge

import (
	"encoding/base64"
	"strings"

	"github.com/pkg/errors"
	device_policy "github.com/s4wave/spacewave/core/device/policy"
)

// ComponentID encodes t as the rpcstream component ID passed to OpenService.
func (t *OpenServiceTarget) ComponentID() string {
	data, _ := t.MarshalVT()
	return base64.RawURLEncoding.EncodeToString(data)
}

// ParseOpenServiceTargetComponentID decodes and validates an OpenService
// rpcstream component ID.
func ParseOpenServiceTargetComponentID(componentID string) (*OpenServiceTarget, error) {
	// Decode the base64url protobuf payload.
	data, err := base64.RawURLEncoding.DecodeString(componentID)
	if err != nil {
		return nil, errors.Wrap(err, "decode open service target")
	}
	target := &OpenServiceTarget{}
	if err := target.UnmarshalVT(data); err != nil {
		return nil, errors.Wrap(err, "decode open service target")
	}

	// Validate the target Space address, plugin ID, and service ID.
	if err := device_policy.ValidateSpaceAddress(target.GetTarget(), "open service target"); err != nil {
		return nil, err
	}
	if strings.TrimSpace(target.GetPluginId()) == "" {
		return nil, errors.New("open service target plugin_id is required")
	}
	if strings.TrimSpace(target.GetServiceId()) == "" {
		return nil, errors.New("open service target service_id is required")
	}
	return target, nil
}
