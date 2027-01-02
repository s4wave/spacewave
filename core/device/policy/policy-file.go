package device_policy

import (
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/net/peer"
)

const (
	// StateDir is the daemon state-root directory containing Device-local files.
	StateDir = "device"
	// StateFile is the generated-JSON policy file name under StateDir.
	StateFile = "policy.json"
	// DefaultMaxFillQueueDepth caps active Forge Worker jobs before background
	// fill pauses when DeviceFillPolicy leaves max_fill_queue_depth unset.
	DefaultMaxFillQueueDepth uint32 = 2
	// DesktopHostLockEnv names the environment variable marking an active
	// interactive desktop session ("1", "true", or an existing lock file path).
	DesktopHostLockEnv = "SPACEWAVE_DESKTOP_HOST_LOCK"
)

// PermitsNodeType reports whether the policy allows nodes of typeID on this
// Device. The allow list holds a few hand-written entries, so a scan is cheap.
func (p *DevicePolicy) PermitsNodeType(typeID string) bool {
	return slices.Contains(p.GetNodeTypeId(), typeID)
}

// LaunchApprovalFor returns the approval this Device holds for spaceID, or an
// empty approval, which grants only the isolated launcher, when it holds none.
func (p *DevicePolicy) LaunchApprovalFor(spaceID string) *LaunchApproval {
	for _, approval := range p.GetLaunchApproval() {
		if approval.GetSpaceId() == spaceID {
			return approval.CloneVT()
		}
	}
	return &LaunchApproval{SpaceId: spaceID}
}

// PermitsSecretPlugin reports whether the policy lets pluginID read, create
// and write the Secrets of spaceID when that Space loads it.
func (p *DevicePolicy) PermitsSecretPlugin(spaceID, pluginID string) bool {
	for _, approval := range p.GetLaunchApproval() {
		if approval.GetSpaceId() == spaceID {
			return slices.Contains(approval.GetSecretPluginIds(), pluginID)
		}
	}
	return false
}

// PermitsSessionGatewayPlugin reports whether the policy lets pluginID list and
// mount Sessions and Spaces across accounts when spaceID loads it.
func (p *DevicePolicy) PermitsSessionGatewayPlugin(spaceID, pluginID string) bool {
	for _, approval := range p.GetLaunchApproval() {
		if approval.GetSpaceId() == spaceID {
			return slices.Contains(approval.GetSessionGatewayPluginIds(), pluginID)
		}
	}
	return false
}

// AutoApprovesPlugins reports whether the policy automatically approves plugin
// manifest roots published in spaceID on this Device.
func (p *DevicePolicy) AutoApprovesPlugins(spaceID string) bool {
	if spaceID == "" {
		return false
	}
	for _, approval := range p.GetLaunchApproval() {
		if approval.GetSpaceId() == spaceID {
			return approval.GetAutoApprovePlugins()
		}
	}
	return false
}

// HasSessionIdentity reports whether the entry names its session by account and
// session ID. A legacy entry names it only by session index.
func (s *ServedSpace) HasSessionIdentity() bool {
	return s.GetAccountId() != "" && s.GetSessionId() != ""
}

// ServesSpace reports whether the policy lists spaceID among the Spaces whose
// Flowgraph nodes this Device runs.
func (p *DevicePolicy) ServesSpace(spaceID string) bool {
	return slices.ContainsFunc(p.GetServedSpace(), func(served *ServedSpace) bool {
		return served.GetSpaceId() == spaceID
	})
}

// FillEnabled reports whether daemon-local policy opts this Device into
// background fill work.
func (p *DevicePolicy) FillEnabled() bool {
	return p.GetFillPolicy().GetFillEnabled()
}

// EffectiveMaxFillQueueDepth returns the configured queue depth cap before
// background fill pauses, defaulting to DefaultMaxFillQueueDepth when unset.
func (p *DevicePolicy) EffectiveMaxFillQueueDepth() uint32 {
	if limit := p.GetFillPolicy().GetMaxFillQueueDepth(); limit > 0 {
		return limit
	}
	return DefaultMaxFillQueueDepth
}

// FillBackpressured reports whether this Device must refuse background fill
// under its local policy, active Forge Worker queue depth, and interactive lock.
func (p *DevicePolicy) FillBackpressured(activeQueueDepth uint32, interactiveActive bool) (bool, string) {
	// Refuse background fill unless daemon-local policy explicitly opts in.
	if !p.FillEnabled() {
		return true, "device fill disabled by local policy"
	}
	if interactiveActive {
		return true, "device interactive session active"
	}
	if activeQueueDepth >= p.EffectiveMaxFillQueueDepth() {
		return true, "device worker queue depth at cap"
	}
	return false, ""
}

// DesktopHostLockFilePath returns the configured lock file path when
// DesktopHostLockEnv points to a file path rather than a boolean literal.
func DesktopHostLockFilePath() string {
	val := strings.TrimSpace(os.Getenv(DesktopHostLockEnv))
	if val == "" || val == "0" || val == "1" || strings.EqualFold(val, "false") || strings.EqualFold(val, "true") {
		return ""
	}
	return val
}

// DesktopHostLocked checks DesktopHostLockEnv for an active interactive desktop
// session lock ("1", "true", or a lock file path present on disk).
func DesktopHostLocked() (bool, string) {
	// Treat unset, "0", and "false" as unlocked.
	val := strings.TrimSpace(os.Getenv(DesktopHostLockEnv))
	if val == "" || val == "0" || strings.EqualFold(val, "false") {
		return false, ""
	}
	if val == "1" || strings.EqualFold(val, "true") {
		return true, "active desktop host lock (" + DesktopHostLockEnv + ")"
	}
	if _, err := os.Stat(val); err == nil { //nolint:gosec // operator-configured lock file path from SPACEWAVE_DESKTOP_HOST_LOCK
		return true, "active desktop host lock file present: " + val
	}
	return false, ""
}

// FilePath returns the Device policy file path under stateRoot.
func FilePath(stateRoot string) string {
	return filepath.Join(stateRoot, StateDir, StateFile)
}

// ReadFile reads the Device policy file under stateRoot, ignoring unknown JSON fields.
func ReadFile(stateRoot string) (*DevicePolicy, error) {
	// Read the policy file, treating a missing file as an empty policy.
	data, err := os.ReadFile(FilePath(stateRoot))
	if os.IsNotExist(err) {
		return &DevicePolicy{}, nil
	}
	if err != nil {
		return nil, errors.Wrap(err, "read device policy")
	}

	// Parse and validate the persisted Device policy.
	policy := &DevicePolicy{}
	if err := policy.UnmarshalJSON(data); err != nil {
		return nil, errors.Wrap(err, "parse device policy")
	}
	if err := Validate(policy); err != nil {
		return nil, err
	}
	return policy, nil
}

// WriteFile writes the Device policy file under stateRoot.
func WriteFile(stateRoot string, policy *DevicePolicy) error {
	// Substitute an empty policy for nil and validate the result.
	if policy == nil {
		policy = &DevicePolicy{}
	}
	if err := Validate(policy); err != nil {
		return err
	}

	// Marshal the policy with a trailing newline.
	data, err := policy.MarshalJSON()
	if err != nil {
		return errors.Wrap(err, "marshal device policy")
	}
	data = append(data, '\n')

	// Ensure the state directory exists and create a sibling temporary file.
	path := FilePath(stateRoot)
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return errors.Wrap(err, "create device policy state directory")
	}
	tmp, err := os.CreateTemp(dir, "."+StateFile+"-*.tmp")
	if err != nil {
		return errors.Wrap(err, "create temporary device policy")
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)

	// Flush the full JSON document to disk and atomically replace the policy file.
	_, err = tmp.Write(data)
	if err == nil {
		err = tmp.Sync()
	}
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return errors.Wrap(err, "write device policy")
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return errors.Wrap(err, "publish device policy")
	}
	return nil
}

// Validate checks the persisted Device policy shape.
func Validate(policy *DevicePolicy) error {
	// Reject node type IDs that are missing or duplicated.
	if value, ok := firstInvalid(policy.GetNodeTypeId()); ok {
		if value == "" {
			return errors.New("device policy node type id is required")
		}
		return errors.Errorf("duplicate device policy node type %q", value)
	}

	// Reject launch approvals without a Space or repeated for one Space.
	spaceIDs := make([]string, 0, len(policy.GetLaunchApproval()))
	for _, approval := range policy.GetLaunchApproval() {
		spaceIDs = append(spaceIDs, approval.GetSpaceId())
	}
	if value, ok := firstInvalid(spaceIDs); ok {
		if value == "" {
			return errors.New("device policy launch approval space id is required")
		}
		return errors.Errorf("duplicate device policy launch approval for space %q", value)
	}

	// Reject served Spaces without a Space or session, or repeated for one Space.
	// A session is named by its identity, or by index for a legacy entry.
	spaceIDs = spaceIDs[:0]
	for _, served := range policy.GetServedSpace() {
		if (served.GetAccountId() == "") != (served.GetSessionId() == "") {
			return errors.Errorf("device policy served space %q names a session by only one of account id and session id", served.GetSpaceId())
		}
		if !served.HasSessionIdentity() && served.GetSessionIndex() == 0 {
			return errors.Errorf("device policy served space %q has no session identity or index", served.GetSpaceId())
		}
		spaceIDs = append(spaceIDs, served.GetSpaceId())
	}
	if value, ok := firstInvalid(spaceIDs); ok {
		if value == "" {
			return errors.New("device policy served space id is required")
		}
		return errors.Errorf("duplicate device policy served space %q", value)
	}

	// Reject an approval listing an empty or repeated child model, plugin or image
	// signer, or a signer that is not a peer ID.
	for _, approval := range policy.GetLaunchApproval() {
		if value, ok := firstInvalid(approval.GetAllowedChildModels()); ok {
			if value == "" {
				return errors.Errorf("launch approval for space %q has an empty child model", approval.GetSpaceId())
			}
			return errors.Errorf("launch approval for space %q repeats child model %q", approval.GetSpaceId(), value)
		}
		if value, ok := firstInvalid(approval.GetSecretPluginIds()); ok {
			if value == "" {
				return errors.Errorf("launch approval for space %q has an empty Secret plugin", approval.GetSpaceId())
			}
			return errors.Errorf("launch approval for space %q repeats Secret plugin %q", approval.GetSpaceId(), value)
		}
		if value, ok := firstInvalid(approval.GetSessionGatewayPluginIds()); ok {
			if value == "" {
				return errors.Errorf("launch approval for space %q has an empty session gateway plugin", approval.GetSpaceId())
			}
			return errors.Errorf("launch approval for space %q repeats session gateway plugin %q", approval.GetSpaceId(), value)
		}
		if value, ok := firstInvalid(approval.GetImageSignerIds()); ok {
			if value == "" {
				return errors.Errorf("launch approval for space %q has an empty image signer", approval.GetSpaceId())
			}
			return errors.Errorf("launch approval for space %q repeats image signer %q", approval.GetSpaceId(), value)
		}
		for _, signer := range approval.GetImageSignerIds() {
			if _, err := peer.IDB58Decode(signer); err != nil {
				return errors.Wrapf(err, "launch approval for space %q: image signer %q", approval.GetSpaceId(), signer)
			}
		}
	}

	// Validate directional cross-Space bridge grants and approved plugin catalogs.
	if err := validateCrossSpaceGrants(policy.GetCrossSpaceGrant()); err != nil {
		return err
	}
	if err := ValidatePluginCatalogSpaces(policy.GetPluginCatalogSpace()); err != nil {
		return err
	}
	return nil
}

// firstInvalid returns the first blank or repeated value in values, with
// blank reported as "", and whether one was found.
func firstInvalid(values []string) (string, bool) {
	seen := make(map[string]struct{}, len(values))
	for _, value := range values {
		if strings.TrimSpace(value) == "" {
			return "", true
		}
		if _, ok := seen[value]; ok {
			return value, true
		}
		seen[value] = struct{}{}
	}
	return "", false
}
