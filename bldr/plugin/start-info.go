package bldr_plugin

import (
	"encoding/base64"
	"path/filepath"
	"sync/atomic"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/net/util/labels"
)

// NewPluginStartInfo constructs a new PluginStartInfo for the default surface.
func NewPluginStartInfo(instanceID, pluginID, instanceKey, manifestRoot string) *PluginStartInfo {
	return NewPluginStartInfoWithSurface(instanceID, pluginID, instanceKey, manifestRoot, PluginHostSurface_PLUGIN_HOST_SURFACE_UNSPECIFIED)
}

// NewPluginStartInfoWithSurface constructs a PluginStartInfo that starts the
// plugin for hostSurface. The surface travels in its own field and never in
// instanceKey, which keeps naming the installation.
func NewPluginStartInfoWithSurface(instanceID, pluginID, instanceKey, manifestRoot string, hostSurface PluginHostSurface) *PluginStartInfo {
	return &PluginStartInfo{
		InstanceId:   instanceID,
		PluginId:     pluginID,
		InstanceKey:  instanceKey,
		ManifestRoot: manifestRoot,
		HostSurface:  hostSurface,
	}
}

// EffectiveSurface returns the surface s selects, with PLUGIN_HOST_SURFACE_UNSPECIFIED
// resolved to PLUGIN_HOST_SURFACE_WEB, which a host that omits the field
// starts.
func (s PluginHostSurface) EffectiveSurface() PluginHostSurface {
	if s == PluginHostSurface_PLUGIN_HOST_SURFACE_UNSPECIFIED {
		return PluginHostSurface_PLUGIN_HOST_SURFACE_WEB
	}
	return s
}

// EffectiveHostSurface returns the surface the host started the plugin for,
// with an unspecified surface resolved to the web surface.
func (m *PluginStartInfo) EffectiveHostSurface() PluginHostSurface {
	return m.GetHostSurface().EffectiveSurface()
}

// HostSurfaceSelector holds the surface one PluginHost starts its plugins for.
// The zero value selects PLUGIN_HOST_SURFACE_UNSPECIFIED, so a host nobody
// configured keeps starting the web surface. It is safe for concurrent use, so
// a host may be configured while the scheduler holds it.
type HostSurfaceSelector struct {
	surface atomic.Int32
}

// Set selects the surface for plugins started afterward.
func (s *HostSurfaceSelector) Set(surface PluginHostSurface) {
	s.surface.Store(int32(surface))
}

// Get returns the selected surface, which may be unspecified.
func (s *HostSurfaceSelector) Get() PluginHostSurface {
	return PluginHostSurface(s.surface.Load())
}

// NewStartInfo constructs the PluginStartInfo of one execution on the
// selected surface.
func (s *HostSurfaceSelector) NewStartInfo(instanceID, pluginID, instanceKey, manifestRoot string) *PluginStartInfo {
	return NewPluginStartInfoWithSurface(instanceID, pluginID, instanceKey, manifestRoot, s.Get())
}

// UnmarshalPluginStartInfoJsonBase64 unmarshals a base64-encoded JSON string into a PluginStartInfo.
func UnmarshalPluginStartInfoJsonBase64(data string) (*PluginStartInfo, error) {
	// Decode the base64-encoded JSON payload.
	jdat, err := base64.StdEncoding.DecodeString(data)
	if err != nil {
		return nil, errors.Wrap(err, "decode base64")
	}

	// Unmarshal the JSON payload into the start info.
	startInfo := &PluginStartInfo{}
	if err := startInfo.UnmarshalJSON(jdat); err != nil {
		return nil, errors.Wrap(err, "unmarshal json")
	}

	return startInfo, nil
}

// Validate checks the plugin meta.
func (m *PluginStartInfo) Validate() error {
	// Validate the instance ID as a DNS label.
	if err := labels.ValidateDNSLabel(m.GetInstanceId()); err != nil {
		return errors.Wrap(err, "instance_id")
	}
	// Validate the plugin ID.
	if err := ValidatePluginID(m.GetPluginId(), true); err != nil {
		return errors.Wrap(err, "plugin_id")
	}
	return nil
}

// MarshalJsonBase64 marshals the start info to base64-encoded json.
func (m *PluginStartInfo) MarshalJsonBase64() (string, error) {
	jdat, err := m.MarshalJSON()
	if err != nil {
		return "", err
	}

	return base64.StdEncoding.EncodeToString(jdat), nil
}

// DebugSocketPath returns the Unix socket where the plugin process serves pprof
// and its identity, inside the host's private pipe directory. The name is
// shorter than the plugin pipe's, so it fits wherever the pipe does.
func (m *PluginStartInfo) DebugSocketPath(pipeRoot string) string {
	return filepath.Join(pipeRoot, ".dbg-"+m.GetInstanceId())
}
