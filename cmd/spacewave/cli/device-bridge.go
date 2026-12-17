//go:build !js

package spacewave_cli

import (
	"context"
	"os"
	"slices"
	"strings"

	"github.com/aperturerobotics/cli"
	"github.com/pkg/errors"
	device_policy "github.com/s4wave/spacewave/core/device/policy"
)

const (
	// bridgePresetLiaison grants an asymmetric personal-to-work Liaison profile:
	// read-only Goals/Questions/Decisions/Assemblies, turn-timing projection,
	// RemoteProviderProxy (with any configured --providers), and fixed-schema
	// availability notices plus PERSON_TEXT on CrossSpaceMail.
	bridgePresetLiaison = "liaison"
	// bridgePresetTrustedTeam grants an internal team profile matching liaison
	// plus free-text agent mail (mail_class=TEXT).
	bridgePresetTrustedTeam = "trusted-team"

	// gladosDefaultPluginID is the default plugin ID targeted by ergonomic presets.
	gladosDefaultPluginID = "glados-core"
	// gladosRemoteProviderProxyServiceID is the SRPC service ID for borrowed LLM routes.
	gladosRemoteProviderProxyServiceID = "glados.provider.RemoteProviderProxy"
	// gladosTurnTimingProjectionServiceID is the SRPC service ID for the turn-timing projection.
	gladosTurnTimingProjectionServiceID = "glados.projection.TurnTiming"
	// gladosCrossSpaceMailServiceID is the SRPC service ID for local cross-Space mail.
	gladosCrossSpaceMailServiceID = "glados.mail.CrossSpaceMail"
)

// deviceBridgeGrantArgs captures flags for `spacewave device bridge grant`.
type deviceBridgeGrantArgs struct {
	// statePath is the daemon state directory holding the policy file.
	statePath string
	// sourceSessionIdx selects the session resolving the source Space.
	sourceSessionIdx int
	// targetSessionIdx selects the session resolving the target Space (0 = same as source).
	targetSessionIdx int
	// fromSpace names the source Space ID or display name.
	fromSpace string
	// toSpace names the target Space ID or display name.
	toSpace string
	// pluginID is the calling plugin ID in the source Space.
	pluginID string
	// targetPluginID is the target plugin ID served in the target Space.
	targetPluginID string
	// grantID optionally overrides the generated deterministic grant ID.
	grantID string
	// preset selects a friendly profile ("liaison" or "trusted-team").
	preset string
	// providers lists provider keys admitted on RemoteProviderProxy.
	providers cli.StringSlice
	// worldTypes lists WorldReadScope specs ("type_id" or "type_id:key_prefix").
	worldTypes cli.StringSlice
	// projections lists target projection names or full SRPC service IDs.
	projections cli.StringSlice
	// mailClasses lists outbound mail classes admitted on CrossSpaceMail.
	mailClasses cli.StringSlice
}

// deviceBridgeRevokeArgs captures flags for `spacewave device bridge revoke`.
type deviceBridgeRevokeArgs struct {
	// statePath is the daemon state directory holding the policy file.
	statePath string
	// sourceSessionIdx selects the session resolving Space names.
	sourceSessionIdx int
	// targetSessionIdx selects the session resolving target Space names (0 = same as source).
	targetSessionIdx int
	// grantID selects one grant directly by ID.
	grantID string
	// pluginID optionally filters by plugin ID when revoking by source/target pair.
	pluginID string
}

// deviceBridgeListArgs captures flags for `spacewave device bridge list`.
type deviceBridgeListArgs struct {
	// statePath is the daemon state directory holding the policy file.
	statePath string
	// output selects "text" or "json".
	output string
}

// newDeviceBridgeCommand builds the `spacewave device bridge` command group.
func newDeviceBridgeCommand() *cli.Command {
	return &cli.Command{
		Name:  "bridge",
		Usage: "manage Device-local directional cross-Space bridge grants",
		Subcommands: []*cli.Command{
			newDeviceBridgeGrantCommand(),
			newDeviceBridgeRevokeCommand(),
			newDeviceBridgeListCommand(),
		},
	}
}

// newDeviceBridgeGrantCommand builds `spacewave device bridge grant`.
func newDeviceBridgeGrantCommand() *cli.Command {
	args := &deviceBridgeGrantArgs{}
	return &cli.Command{
		Name:      "grant",
		Usage:     "grant a directional cross-Space bridge from a source Space plugin to a target Space",
		ArgsUsage: "[<source-space> <target-space>]",
		Flags:     args.BuildFlags(),
		Action:    args.Run,
	}
}

// newDeviceBridgeRevokeCommand builds `spacewave device bridge revoke`.
func newDeviceBridgeRevokeCommand() *cli.Command {
	args := &deviceBridgeRevokeArgs{}
	return &cli.Command{
		Name:      "revoke",
		Usage:     "revoke one Device-local cross-Space bridge grant immediately",
		ArgsUsage: "[<grant-id> | <source-space> <target-space>]",
		Flags:     args.BuildFlags(),
		Action:    args.Run,
	}
}

// newDeviceBridgeListCommand builds `spacewave device bridge list`.
func newDeviceBridgeListCommand() *cli.Command {
	args := &deviceBridgeListArgs{}
	return &cli.Command{
		Name:   "list",
		Usage:  "list Device-local cross-Space bridge grants",
		Flags:  args.BuildFlags(),
		Action: args.Run,
	}
}

// BuildFlags returns flags for `spacewave device bridge grant`.
func (a *deviceBridgeGrantArgs) BuildFlags() []cli.Flag {
	return append(daemonClientFlags(&a.statePath),
		&cli.IntFlag{
			Name:        "session-index",
			Usage:       "session index that resolves the source Space name",
			EnvVars:     []string{"SPACEWAVE_SESSION_INDEX"},
			Value:       1,
			Destination: &a.sourceSessionIdx,
		},
		&cli.IntFlag{
			Name:        "target-session-index",
			Usage:       "session index that resolves the target Space name (0 uses --session-index)",
			Value:       0,
			Destination: &a.targetSessionIdx,
		},
		&cli.StringFlag{
			Name:        "from",
			Usage:       "source Space ID or name (may also be passed as first positional argument)",
			Destination: &a.fromSpace,
		},
		&cli.StringFlag{
			Name:        "to",
			Usage:       "target Space ID or name (may also be passed as second positional argument)",
			Destination: &a.toSpace,
		},
		&cli.StringFlag{
			Name:        "plugin",
			Usage:       "calling plugin ID in the source Space",
			Value:       gladosDefaultPluginID,
			Destination: &a.pluginID,
		},
		&cli.StringFlag{
			Name:        "target-plugin",
			Usage:       "target plugin ID serving projections/services in the target Space",
			Value:       gladosDefaultPluginID,
			Destination: &a.targetPluginID,
		},
		&cli.StringFlag{
			Name:        "grant-id",
			Usage:       "explicit grant ID (defaults to <source>-to-<target>-<plugin>)",
			Destination: &a.grantID,
		},
		&cli.StringFlag{
			Name:        "preset",
			Usage:       "ergonomic scope preset: liaison or trusted-team",
			Destination: &a.preset,
		},
		&cli.StringSliceFlag{
			Name:        "providers",
			Usage:       "comma-separated or repeated target provider keys admitted on RemoteProviderProxy",
			Destination: &a.providers,
		},
		&cli.StringSliceFlag{
			Name:        "world-types",
			Usage:       "comma-separated or repeated World ObjectType scopes (type_id or type_id:key_prefix)",
			Destination: &a.worldTypes,
		},
		&cli.StringSliceFlag{
			Name:        "projections",
			Usage:       "comma-separated or repeated target projections (for example, turn-timing)",
			Destination: &a.projections,
		},
		&cli.StringSliceFlag{
			Name:        "mail-classes",
			Usage:       "comma-separated or repeated CrossSpaceMail classes (for example, FOCUS_FLOW,OFF_DUTY,PERSON_TEXT,TEXT)",
			Destination: &a.mailClasses,
		},
	)
}

// BuildFlags returns flags for `spacewave device bridge revoke`.
func (a *deviceBridgeRevokeArgs) BuildFlags() []cli.Flag {
	return append(daemonClientFlags(&a.statePath),
		&cli.IntFlag{
			Name:        "session-index",
			Usage:       "session index that resolves the source Space name",
			EnvVars:     []string{"SPACEWAVE_SESSION_INDEX"},
			Value:       1,
			Destination: &a.sourceSessionIdx,
		},
		&cli.IntFlag{
			Name:        "target-session-index",
			Usage:       "session index that resolves the target Space name (0 uses --session-index)",
			Value:       0,
			Destination: &a.targetSessionIdx,
		},
		&cli.StringFlag{
			Name:        "grant-id",
			Usage:       "grant ID to revoke",
			Destination: &a.grantID,
		},
		&cli.StringFlag{
			Name:        "plugin",
			Usage:       "plugin ID filter when revoking by source and target Spaces",
			Destination: &a.pluginID,
		},
	)
}

// BuildFlags returns flags for `spacewave device bridge list`.
func (a *deviceBridgeListArgs) BuildFlags() []cli.Flag {
	return append(daemonClientFlags(&a.statePath),
		&cli.StringFlag{
			Name:        "output",
			Usage:       "output format: text or json",
			Value:       "text",
			Destination: &a.output,
		},
	)
}

// CrossSpaceGrantSpec holds normalized inputs for BuildCrossSpaceGrant.
type CrossSpaceGrantSpec struct {
	// GrantID overrides the deterministic ID when non-empty.
	GrantID string
	// Source is the source Space address.
	Source *device_policy.SpaceAddress
	// Target is the target Space address.
	Target *device_policy.SpaceAddress
	// PluginID is the calling plugin ID in Source.
	PluginID string
	// TargetPluginID is the target plugin ID in Target.
	TargetPluginID string
	// Preset optionally selects "liaison" or "trusted-team".
	Preset string
	// Providers lists admitted RemoteProviderProxy provider keys.
	Providers []string
	// WorldTypes lists WorldReadScope entries ("type_id" or "type_id:key_prefix").
	WorldTypes []string
	// Projections lists projection names or service IDs.
	Projections []string
	// MailClasses lists admitted CrossSpaceMail outbound classes.
	MailClasses []string
}

// BuildCrossSpaceGrant expands ergonomic presets and explicit scope flags into
// a validated DevicePolicy CrossSpaceGrant.
func BuildCrossSpaceGrant(spec CrossSpaceGrantSpec) (*device_policy.CrossSpaceGrant, error) {
	// Normalize plugin identities and validate endpoints.
	if err := device_policy.ValidateSpaceAddress(spec.Source, "source"); err != nil {
		return nil, err
	}
	if err := device_policy.ValidateSpaceAddress(spec.Target, "target"); err != nil {
		return nil, err
	}
	pluginID := strings.TrimSpace(spec.PluginID)
	if pluginID == "" {
		pluginID = gladosDefaultPluginID
	}
	targetPluginID := strings.TrimSpace(spec.TargetPluginID)
	if targetPluginID == "" {
		targetPluginID = gladosDefaultPluginID
	}
	grantID := strings.TrimSpace(spec.GrantID)
	if grantID == "" {
		grantID = spec.Source.GetSpaceId() + "-to-" + spec.Target.GetSpaceId() + "-" + pluginID
	}

	// Collect world_read and service_call scopes from the preset and explicit flags.
	worldRead := make([]*device_policy.WorldReadScope, 0, 4)
	addWorldRead := func(typeID, keyPrefix string) {
		for _, existing := range worldRead {
			if existing.GetTypeId() == typeID && existing.GetKeyPrefix() == keyPrefix {
				return
			}
		}
		worldRead = append(worldRead, &device_policy.WorldReadScope{
			TypeId:    typeID,
			KeyPrefix: keyPrefix,
		})
	}
	serviceCalls := make([]*device_policy.ServiceCallScope, 0, 3)
	addServiceParam := func(svcPluginID, serviceID, key, value string) {
		// Find or append the service scope entry, then attach any non-empty param.
		var scope *device_policy.ServiceCallScope
		for _, existing := range serviceCalls {
			if existing.GetPluginId() == svcPluginID && existing.GetServiceId() == serviceID {
				scope = existing
				break
			}
		}
		if scope == nil {
			scope = &device_policy.ServiceCallScope{
				PluginId:  svcPluginID,
				ServiceId: serviceID,
			}
			serviceCalls = append(serviceCalls, scope)
		}
		if key == "" {
			return
		}
		for _, p := range scope.GetParams() {
			if p.GetKey() == key && p.GetValue() == value {
				return
			}
		}
		scope.Params = append(scope.Params, &device_policy.ScopeParam{Key: key, Value: value})
	}

	// Expand friendly presets into concrete typed scopes.
	switch strings.ToLower(strings.TrimSpace(spec.Preset)) {
	case "":
	case bridgePresetLiaison:
		for _, t := range []string{"glados/goal", "glados/question", "glados/decision", "glados/assembly"} {
			addWorldRead(t, "")
		}
		addServiceParam(targetPluginID, gladosTurnTimingProjectionServiceID, "", "")
		for _, cls := range []string{"FOCUS_FLOW", "OFF_DUTY", "PERSON_TEXT"} {
			addServiceParam(targetPluginID, gladosCrossSpaceMailServiceID, "mail_class", cls)
		}
	case bridgePresetTrustedTeam:
		for _, t := range []string{"glados/goal", "glados/question", "glados/decision", "glados/assembly"} {
			addWorldRead(t, "")
		}
		addServiceParam(targetPluginID, gladosTurnTimingProjectionServiceID, "", "")
		for _, cls := range []string{"FOCUS_FLOW", "OFF_DUTY", "PERSON_TEXT", "TEXT"} {
			addServiceParam(targetPluginID, gladosCrossSpaceMailServiceID, "mail_class", cls)
		}
	default:
		return nil, errors.Errorf("unknown bridge preset %q (expected liaison or trusted-team)", spec.Preset)
	}

	// Apply explicit --world-types, --providers, --projections, and --mail-classes overrides.
	for _, raw := range splitCommaFlagValues(spec.WorldTypes) {
		typeID, prefix, _ := strings.Cut(raw, ":")
		typeID = strings.TrimSpace(typeID)
		prefix = strings.TrimSpace(prefix)
		if typeID == "" {
			return nil, errors.Errorf("invalid --world-types entry %q: type_id is required", raw)
		}
		addWorldRead(typeID, prefix)
	}
	for _, providerKey := range splitCommaFlagValues(spec.Providers) {
		addServiceParam(targetPluginID, gladosRemoteProviderProxyServiceID, "provider", providerKey)
	}
	for _, proj := range splitCommaFlagValues(spec.Projections) {
		serviceID := normalizeProjectionServiceID(proj)
		if serviceID == gladosRemoteProviderProxyServiceID || serviceID == gladosCrossSpaceMailServiceID {
			return nil, errors.Errorf("--projections cannot admit param-scoped service %q; use --providers or --mail-classes", serviceID)
		}
		addServiceParam(targetPluginID, serviceID, "", "")
	}
	for _, mailClass := range splitCommaFlagValues(spec.MailClasses) {
		normalized := strings.ToUpper(strings.TrimSpace(mailClass))
		switch normalized {
		case "FOCUS_FLOW", "OFF_DUTY", "PERSON_TEXT", "TEXT":
		default:
			return nil, errors.Errorf("unknown --mail-classes value %q (expected FOCUS_FLOW, OFF_DUTY, PERSON_TEXT, or TEXT)", mailClass)
		}
		addServiceParam(targetPluginID, gladosCrossSpaceMailServiceID, "mail_class", normalized)
	}

	// Build and validate the resulting CrossSpaceGrant.
	grant := &device_policy.CrossSpaceGrant{
		GrantId:     grantID,
		Source:      spec.Source.CloneVT(),
		PluginId:    pluginID,
		Target:      spec.Target.CloneVT(),
		WorldRead:   worldRead,
		ServiceCall: serviceCalls,
	}
	if err := device_policy.Validate(&device_policy.DevicePolicy{CrossSpaceGrant: []*device_policy.CrossSpaceGrant{grant}}); err != nil {
		return nil, err
	}
	return grant, nil
}

// splitCommaFlagValues splits comma-separated flag entries, trims whitespace,
// and drops blanks.
func splitCommaFlagValues(values []string) []string {
	var out []string
	for _, item := range values {
		for _, part := range strings.Split(item, ",") {
			part = strings.TrimSpace(part)
			if part != "" {
				out = append(out, part)
			}
		}
	}
	return out
}

// normalizeProjectionServiceID maps friendly projection names such as
// "turn-timing" to their canonical SRPC service ID.
func normalizeProjectionServiceID(name string) string {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "turn-timing", "turntiming":
		return gladosTurnTimingProjectionServiceID
	default:
		return strings.TrimSpace(name)
	}
}

// Run resolves the source and target Space addresses and writes the grant into
// DevicePolicy, reloading the running daemon.
func (a *deviceBridgeGrantArgs) Run(c *cli.Context) error {
	// Accept positional <source> <target> or --from / --to flags.
	fromName := strings.TrimSpace(a.fromSpace)
	toName := strings.TrimSpace(a.toSpace)
	argIdx := 0
	if fromName == "" && argIdx < c.NArg() {
		fromName = strings.TrimSpace(c.Args().Get(argIdx))
		argIdx++
	}
	if toName == "" && argIdx < c.NArg() {
		toName = strings.TrimSpace(c.Args().Get(argIdx))
	}
	if fromName == "" || toName == "" {
		return errors.New("source and target Spaces are required (pass <source> <target> or --from/--to)")
	}

	// Resolve both Space addresses against the daemon and persist the grant.
	return runDevicePolicyMutation(c, a.statePath, func(client *sdkClient, policy *device_policy.DevicePolicy) error {
		// Resolve source and target Spaces and construct the validated grant.
		srcAddr, err := resolveSpaceAddress(c.Context, client, a.sourceSessionIdx, fromName)
		if err != nil {
			return errors.Wrap(err, "resolve source Space")
		}
		targetSessionIdx := a.targetSessionIdx
		if targetSessionIdx == 0 {
			targetSessionIdx = a.sourceSessionIdx
		}
		dstAddr, err := resolveSpaceAddress(c.Context, client, targetSessionIdx, toName)
		if err != nil {
			return errors.Wrap(err, "resolve target Space")
		}
		grant, err := BuildCrossSpaceGrant(CrossSpaceGrantSpec{
			GrantID:        a.grantID,
			Source:         srcAddr,
			Target:         dstAddr,
			PluginID:       a.pluginID,
			TargetPluginID: a.targetPluginID,
			Preset:         a.preset,
			Providers:      a.providers.Value(),
			WorldTypes:     a.worldTypes.Value(),
			Projections:    a.projections.Value(),
			MailClasses:    a.mailClasses.Value(),
		})
		if err != nil {
			return err
		}

		// Reject explicit --grant-id collision with a different directional tuple.
		for _, existing := range policy.CrossSpaceGrant {
			sameTuple := existing.GetPluginId() == grant.GetPluginId() &&
				device_policy.SpaceAddressEqual(existing.GetSource(), grant.GetSource()) &&
				device_policy.SpaceAddressEqual(existing.GetTarget(), grant.GetTarget())
			if existing.GetGrantId() == grant.GetGrantId() && !sameTuple {
				return errors.Errorf("grant id %q already belongs to a different cross-space bridge", grant.GetGrantId())
			}
		}

		// Replace any existing grant covering the same directional tuple.
		policy.CrossSpaceGrant = slices.DeleteFunc(policy.CrossSpaceGrant, func(existing *device_policy.CrossSpaceGrant) bool {
			return existing.GetPluginId() == grant.GetPluginId() &&
				device_policy.SpaceAddressEqual(existing.GetSource(), grant.GetSource()) &&
				device_policy.SpaceAddressEqual(existing.GetTarget(), grant.GetTarget())
		})
		policy.CrossSpaceGrant = append(policy.CrossSpaceGrant, grant)
		return nil
	})
}

// Run removes matching CrossSpaceGrant entries from DevicePolicy and reloads
// the running daemon.
func (a *deviceBridgeRevokeArgs) Run(c *cli.Context) error {
	// Accept either a single grant ID or a <source> <target> pair.
	grantID := strings.TrimSpace(a.grantID)
	var fromName, toName string
	if grantID == "" {
		switch c.NArg() {
		case 1:
			grantID = strings.TrimSpace(c.Args().Get(0))
		case 2:
			fromName = strings.TrimSpace(c.Args().Get(0))
			toName = strings.TrimSpace(c.Args().Get(1))
		default:
			return errors.New("pass <grant-id> or <source-space> <target-space>")
		}
	}

	// Mutate policy and reload the daemon so active leases cancel immediately.
	return runDevicePolicyMutation(c, a.statePath, func(client *sdkClient, policy *device_policy.DevicePolicy) error {
		// Delete directly by grant ID when one was supplied.
		before := len(policy.CrossSpaceGrant)
		if grantID != "" {
			policy.CrossSpaceGrant = slices.DeleteFunc(policy.CrossSpaceGrant, func(existing *device_policy.CrossSpaceGrant) bool {
				return existing.GetGrantId() == grantID
			})
			if len(policy.CrossSpaceGrant) == before {
				return errors.Errorf("no cross-space bridge grant %q found", grantID)
			}
			return nil
		}

		// Otherwise resolve the source and target Space addresses.
		srcAddr, err := resolveSpaceAddress(c.Context, client, a.sourceSessionIdx, fromName)
		if err != nil {
			return errors.Wrap(err, "resolve source Space")
		}
		targetSessionIdx := a.targetSessionIdx
		if targetSessionIdx == 0 {
			targetSessionIdx = a.sourceSessionIdx
		}
		dstAddr, err := resolveSpaceAddress(c.Context, client, targetSessionIdx, toName)
		if err != nil {
			return errors.Wrap(err, "resolve target Space")
		}

		// Remove matching directional grants and refuse a no-op revoke.
		pluginFilter := strings.TrimSpace(a.pluginID)
		policy.CrossSpaceGrant = slices.DeleteFunc(policy.CrossSpaceGrant, func(existing *device_policy.CrossSpaceGrant) bool {
			if !device_policy.SpaceAddressEqual(existing.GetSource(), srcAddr) ||
				!device_policy.SpaceAddressEqual(existing.GetTarget(), dstAddr) {
				return false
			}
			return pluginFilter == "" || existing.GetPluginId() == pluginFilter
		})
		if len(policy.CrossSpaceGrant) == before {
			return errors.Errorf("no cross-space bridge grant from %s to %s found", srcAddr.GetSpaceId(), dstAddr.GetSpaceId())
		}
		return nil
	})
}

// Run prints the Device's configured cross-Space bridge grants.
func (a *deviceBridgeListArgs) Run(c *cli.Context) error {
	// Read the persisted Device policy from the resolved state directory.
	resolvedStatePath, _, err := resolveDeviceDaemonPaths(c, a.statePath)
	if err != nil {
		return err
	}
	policy, err := device_policy.ReadFile(resolvedStatePath)
	if err != nil {
		return err
	}

	// Render either JSON or concise human-readable text.
	if strings.EqualFold(strings.TrimSpace(a.output), "json") {
		outPolicy := &device_policy.DevicePolicy{
			Revision:        policy.GetRevision(),
			CrossSpaceGrant: policy.GetCrossSpaceGrant(),
		}
		data, err := outPolicy.MarshalJSON()
		if err != nil {
			return err
		}
		_, err = os.Stdout.Write(append(data, '\n'))
		return err
	}
	if len(policy.GetCrossSpaceGrant()) == 0 {
		_, err = os.Stdout.WriteString("no cross-space bridge grants configured\n")
		return err
	}
	var sb strings.Builder
	for _, grant := range policy.GetCrossSpaceGrant() {
		sb.WriteString(grant.GetGrantId())
		sb.WriteString(": ")
		sb.WriteString(grant.GetPluginId())
		sb.WriteString(" @ ")
		sb.WriteString(grant.GetSource().GetSpaceId())
		sb.WriteString(" -> ")
		sb.WriteString(grant.GetTarget().GetSpaceId())
		sb.WriteString("\n")
	}
	_, err = os.Stdout.WriteString(sb.String())
	return err
}

// resolveSpaceAddress resolves a Space ID or display name in sessionIdx into a
// full DevicePolicy SpaceAddress carrying provider, account, and Space ID.
func resolveSpaceAddress(
	ctx context.Context,
	client *sdkClient,
	sessionIdxInt int,
	spaceNameOrID string,
) (*device_policy.SpaceAddress, error) {
	// Mount the selected session to inspect its provider/account identity and Space list.
	sessionIdx, err := sessionIndexFromInt(sessionIdxInt)
	if err != nil {
		return nil, err
	}
	sess, err := client.mountSession(ctx, sessionIdx)
	if err != nil {
		return nil, err
	}
	defer sess.Release()

	// Read the Session's provider/account identity and resolve the Space ID.
	info, err := sess.GetSessionInfo(ctx)
	if err != nil {
		return nil, errors.Wrap(err, "get session info")
	}
	provRef := info.GetSessionRef().GetProviderResourceRef()
	spaceID, err := client.resolveSpaceID(ctx, sess, spaceNameOrID)
	if err != nil {
		return nil, err
	}
	return &device_policy.SpaceAddress{
		ProviderId: provRef.GetProviderId(),
		AccountId:  provRef.GetProviderAccountId(),
		SpaceId:    spaceID,
	}, nil
}
