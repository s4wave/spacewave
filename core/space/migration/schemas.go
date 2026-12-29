package space_migration

import (
	"context"
	"maps"
	"path"
	"slices"
	"strings"

	"github.com/pkg/errors"
	forge_dashboard "github.com/s4wave/spacewave/core/forge/dashboard"
	space_world "github.com/s4wave/spacewave/core/space/world"
	"github.com/s4wave/spacewave/db/block"
	git_block "github.com/s4wave/spacewave/db/git/block"
	git_world "github.com/s4wave/spacewave/db/git/world"
	kvtx_block "github.com/s4wave/spacewave/db/kvtx/block"
	unixfs_block "github.com/s4wave/spacewave/db/unixfs/block"
	"github.com/s4wave/spacewave/db/world"
	forge_cluster "github.com/s4wave/spacewave/forge/cluster"
	forge_execution "github.com/s4wave/spacewave/forge/execution"
	forge_job "github.com/s4wave/spacewave/forge/job"
	forge_pass "github.com/s4wave/spacewave/forge/pass"
	forge_target "github.com/s4wave/spacewave/forge/target"
	forge_task "github.com/s4wave/spacewave/forge/task"
	forge_value "github.com/s4wave/spacewave/forge/value"
	forge_worker "github.com/s4wave/spacewave/forge/worker"
	s4wave_alarm "github.com/s4wave/spacewave/sdk/alarm"
	s4wave_appconnector "github.com/s4wave/spacewave/sdk/appconnector"
	s4wave_backup "github.com/s4wave/spacewave/sdk/backup"
	s4wave_camera "github.com/s4wave/spacewave/sdk/camera"
	s4wave_canvas "github.com/s4wave/spacewave/sdk/canvas"
	s4wave_chat "github.com/s4wave/spacewave/sdk/chat"
	s4wave_device "github.com/s4wave/spacewave/sdk/device"
	s4wave_display "github.com/s4wave/spacewave/sdk/display"
	s4wave_flowgraph "github.com/s4wave/spacewave/sdk/flowgraph"
	s4wave_layout "github.com/s4wave/spacewave/sdk/layout"
	s4wave_layout_world "github.com/s4wave/spacewave/sdk/layout/world"
	s4wave_secret "github.com/s4wave/spacewave/sdk/secret"
	s4wave_sshhost "github.com/s4wave/spacewave/sdk/sshhost"
	s4wave_terminal "github.com/s4wave/spacewave/sdk/terminal"
)

// AddReference records a nonempty typed identity in payload order.
func (i *Inspection) AddReference(kind ReferenceKind, value string) {
	if value != "" {
		i.References = append(i.References, TypedReference{Kind: kind, Value: value})
	}
}

func inspectSpaceSettings(ctx context.Context, object *ObjectDescriptor) (*Inspection, error) {
	// Decode the SpaceSettings payload and require a readable body.
	settings, err := world.LookupObjectBody[space_world.SpaceSettings](ctx, object.World, object.ObjectKey)
	if err != nil {
		return nil, errors.Wrap(err, "decode SpaceSettings payload")
	}

	// Start the SpaceSettings inspection with no references.
	out := &Inspection{}
	if settings == nil {
		return out, nil
	}

	// Normalize the SpaceSettings index path to its object key.
	indexPath := strings.TrimPrefix(path.Clean("/"+settings.GetIndexPath()), "/")
	if after, ok := strings.CutPrefix(indexPath, "-/"); ok {
		indexPath = after
	}
	if objectKey, _, ok := strings.Cut(indexPath, "/-/"); ok {
		indexPath = objectKey
	} else {
		indexPath = strings.TrimSuffix(indexPath, "/-")
	}

	// Record the SpaceSettings index object as a migration reference.
	if indexPath != "" {
		out.References = append(out.References, TypedReference{Kind: ReferenceObjectKey, Value: indexPath})
	}
	return out, nil
}

func inspectCanvas(ctx context.Context, object *ObjectDescriptor) (*Inspection, error) {
	state, err := s4wave_canvas.LookupCanvasState(ctx, object.World, object.ObjectKey)
	if err != nil {
		return nil, errors.Wrap(err, "decode Canvas payload")
	}
	return inspectCanvasState(ctx, object, state)
}

func inspectObjectLayout(ctx context.Context, object *ObjectDescriptor) (*Inspection, error) {
	layoutObject, err := world.LookupObjectBody[s4wave_layout_world.ObjectLayout](ctx, object.World, object.ObjectKey)
	if err != nil {
		return nil, errors.Wrap(err, "decode ObjectLayout payload")
	}
	return inspectObjectLayoutPayload(layoutObject)
}

// inspectLayoutRow emits the object keys in nested layout rows and tab sets.
func inspectLayoutRow(row *s4wave_layout.RowDef, addReference func(ReferenceKind, string)) error {
	// Ignore a missing row before traversing its children.
	if row == nil {
		return nil
	}

	// Visit nested rows and tab sets in their stored order.
	for _, child := range row.GetChildren() {
		if child == nil {
			continue
		}
		if nested := child.GetRow(); nested != nil {
			if err := inspectLayoutRow(nested, addReference); err != nil {
				return err
			}
		}
		if tabs := child.GetTabSet(); tabs != nil {
			if err := inspectLayoutTabs(tabs.GetChildren(), addReference); err != nil {
				return err
			}
		}
	}
	return nil
}

// inspectLayoutTabs decodes tab payloads and emits their World object keys.
func inspectLayoutTabs(tabs []*s4wave_layout.TabDef, addReference func(ReferenceKind, string)) error {
	// Decode each populated tab before emitting its object reference.
	for _, tab := range tabs {
		if tab == nil || len(tab.GetData()) == 0 {
			continue
		}
		payload := s4wave_layout_world.NewObjectLayoutTab("", nil, "")
		if err := payload.UnmarshalVT(tab.GetData()); err != nil {
			return errors.Wrap(err, "decode ObjectLayout tab payload")
		}
		if key := payload.GetObjectInfo().GetWorldObjectInfo().GetObjectKey(); key != "" {
			addReference(ReferenceObjectKey, key)
		}
	}
	return nil
}

func inspectSecret(ctx context.Context, object *ObjectDescriptor) (*Inspection, error) {
	secret, err := world.LookupObjectBody[s4wave_secret.Secret](ctx, object.World, object.ObjectKey)
	if err != nil {
		return nil, errors.Wrap(err, "decode Secret envelope")
	}
	return inspectSecretPayload(secret)
}

func inspectDevice(ctx context.Context, object *ObjectDescriptor) (*Inspection, error) {
	device, err := world.LookupObjectBody[s4wave_device.Device](ctx, object.World, object.ObjectKey)
	if err != nil {
		return nil, errors.Wrap(err, "decode Device payload")
	}
	return inspectDevicePayload(device)
}

func inspectFlowgraph(ctx context.Context, object *ObjectDescriptor) (*Inspection, error) {
	// Decode the Flowgraph payload before collecting its references.
	graph, err := world.LookupObjectBody[s4wave_flowgraph.Flowgraph](ctx, object.World, object.ObjectKey)
	if err != nil {
		return nil, errors.Wrap(err, "decode Flowgraph payload")
	}

	// Collect the Step Target references and the placement destinations.
	out := inspectFlowgraphTargets(graph)
	for _, key := range flowgraphPlacementKeys(object) {
		out.AddReference(ReferenceObjectKey, key)
	}
	return out, nil
}

func inspectFlowgraphRun(ctx context.Context, object *ObjectDescriptor) (*Inspection, error) {
	return inspectForgePayload[s4wave_flowgraph.FlowgraphRun](ctx, object, "Flowgraph run", inspectFlowgraphRunFields)
}

func inspectTerminal(ctx context.Context, object *ObjectDescriptor) (*Inspection, error) {
	terminal, err := world.LookupObjectBody[s4wave_terminal.Terminal](ctx, object.World, object.ObjectKey)
	if err != nil {
		return nil, errors.Wrap(err, "decode Terminal payload")
	}
	return inspectTerminalPayload(terminal)
}

func inspectCamera(ctx context.Context, object *ObjectDescriptor) (*Inspection, error) {
	camera, err := world.LookupObjectBody[s4wave_camera.Camera](ctx, object.World, object.ObjectKey)
	if err != nil {
		return nil, errors.Wrap(err, "decode Camera payload")
	}
	return inspectCapabilityPayload(camera.GetDeviceObjectKey(), camera.GetCapabilityId()), nil
}

func inspectDisplay(ctx context.Context, object *ObjectDescriptor) (*Inspection, error) {
	display, err := world.LookupObjectBody[s4wave_display.Display](ctx, object.World, object.ObjectKey)
	if err != nil {
		return nil, errors.Wrap(err, "decode Display payload")
	}
	return inspectCapabilityPayload(display.GetDeviceObjectKey(), display.GetCapabilityId()), nil
}

func inspectSSHHost(ctx context.Context, object *ObjectDescriptor) (*Inspection, error) {
	host, err := world.LookupObjectBody[s4wave_sshhost.SshHost](ctx, object.World, object.ObjectKey)
	if err != nil {
		return nil, errors.Wrap(err, "decode SSH Host payload")
	}
	return inspectSSHHostPayload(host)
}

func inspectAppConnector(ctx context.Context, object *ObjectDescriptor) (*Inspection, error) {
	conn, err := world.LookupObjectBody[s4wave_appconnector.AppConnector](ctx, object.World, object.ObjectKey)
	if err != nil {
		return nil, errors.Wrap(err, "decode AppConnector payload")
	}
	return inspectAppConnectorPayload(conn)
}

func inspectAppSnapshot(ctx context.Context, object *ObjectDescriptor) (*Inspection, error) {
	// A snapshot holds fetched bodies and references nothing. Require a
	// decodable payload.
	if _, err := world.LookupObjectBody[s4wave_appconnector.AppSnapshot](ctx, object.World, object.ObjectKey); err != nil {
		return nil, errors.Wrap(err, "decode AppSnapshot payload")
	}
	return &Inspection{}, nil
}

func inspectChatMessage(ctx context.Context, object *ObjectDescriptor) (*Inspection, error) {
	message, err := world.LookupObjectBody[s4wave_chat.ChatMessage](ctx, object.World, object.ObjectKey)
	if err != nil {
		return nil, errors.Wrap(err, "decode chat message payload")
	}
	return inspectChatMessagePayload(message)
}

// inspectFlowgraphTargets collects the object keys and block stores that the
// Targets of a Flowgraph's Steps reference, and the object each node binds.
func inspectFlowgraphTargets(graph *s4wave_flowgraph.Flowgraph) *Inspection {
	out := &Inspection{}
	for _, id := range slices.Sorted(maps.Keys(graph.GetNodes())) {
		out.AddReference(ReferenceObjectKey, graph.GetNodes()[id].GetObjectKey())
		target := graph.GetNodes()[id].GetStep().GetTarget()
		for _, input := range target.GetInputs() {
			out.AddReference(ReferenceObjectKey, input.GetWorldObject().GetObjectKey())
		}
		inspectForgeValues(out.AddReference, flowgraphTargetValues(target))
	}
	return out
}

// flowgraphTargetValues returns the in-line Values of a Target's inputs and outputs.
func flowgraphTargetValues(target *forge_target.Target) []*forge_value.Value {
	var values []*forge_value.Value
	for _, input := range target.GetInputs() {
		values = append(values, input.GetValue())
	}
	for _, output := range target.GetOutputs() {
		values = append(values, output.GetValue())
	}
	return values
}

// flowgraphRunKeyFields returns the required Space-local object keys a run
// holds: its Flowgraph, Job, parent callback run and Task, each activation's
// Task, child run and actor, each arrival's Task or event object, each Step's
// last settled activation, each paused branch's gate object, and the object
// keys in its immutable placement snapshot. cluster_key is handled separately
// because a Cluster need not be part of every partial move. The pinned graph
// is a child block of the run and moves with the block migration, not with the
// run payload.
func flowgraphRunKeyFields(run *s4wave_flowgraph.FlowgraphRun) []*string {
	// Collect the run identity, parent callback, and activation keys.
	fields := []*string{&run.FlowgraphKey, &run.JobKey}
	if callback := run.GetParentCallback(); callback.GetParentRunKey() != "" || callback.GetParentTaskKey() != "" {
		fields = append(fields, &callback.ParentRunKey, &callback.ParentTaskKey)
	}
	for _, activation := range run.GetActivations() {
		fields = append(fields, &activation.TaskKey, &activation.ChildRunKey, &activation.ActorKey)
		for _, input := range activation.GetInputs() {
			fields = append(fields, flowgraphArrivalKeyFields(input)...)
		}
		for _, input := range activation.GetInbox() {
			fields = append(fields, flowgraphArrivalKeyFields(input.GetArrival())...)
		}
	}

	// Collect waiting arrivals, settled activations, paused gates, and placements.
	for _, arrival := range run.GetArrivals() {
		fields = append(fields, flowgraphArrivalKeyFields(arrival)...)
	}
	for _, id := range slices.Sorted(maps.Keys(run.GetSettled())) {
		settled := run.GetSettled()[id]
		fields = append(fields, &settled.TaskKey, &settled.ChildRunKey, &settled.ActorKey)
	}
	for _, branch := range run.GetPausedBranches() {
		fields = append(fields, &branch.GateObjectKey)
	}
	for _, id := range slices.Sorted(maps.Keys(run.GetPlacements())) {
		for _, placement := range run.GetPlacements()[id].GetCopies() {
			fields = append(fields, &placement.ObjectKey)
		}
	}
	return fields
}

// flowgraphArrivalKeyFields returns the object key an arrival's source
// references: a Task key for a Task output and a World object key for an event.
// A start arrival references no object key.
func flowgraphArrivalKeyFields(arrival *s4wave_flowgraph.FlowgraphArrival) []*string {
	if output := arrival.GetTaskOutput(); output != nil {
		return []*string{&output.TaskKey}
	}
	if event := arrival.GetEvent(); event != nil {
		return []*string{&event.ObjectKey}
	}
	return nil
}

// inspectFlowgraphRunFields collects each distinct required object key of a run.
// cluster_key is intentionally omitted because TypedHandler.Inspect appends
// every ReferenceObjectKey to inspection.Dependencies and Planner.Plan enqueues
// every dependency into the move closure, which would pull an unrelated Cluster
// into partial moves or block when the Cluster is absent.
func inspectFlowgraphRunFields(run *s4wave_flowgraph.FlowgraphRun, addReference func(ReferenceKind, string)) error {
	// Emit each required object key at its first occurrence in the run.
	seen := make(map[string]struct{})
	for _, field := range flowgraphRunKeyFields(run) {
		if _, ok := seen[*field]; ok {
			continue
		}
		seen[*field] = struct{}{}
		addReference(ReferenceObjectKey, *field)
	}
	return nil
}

// rewriteFlowgraphRunFields remaps each object key of a run in place.
// Required keys fail if unmapped; cluster_key is remapped when its Cluster is
// part of the move and cleared otherwise so the moved run never points at a
// missing or unrelated Cluster in the destination Space.
func rewriteFlowgraphRunFields(run *s4wave_flowgraph.FlowgraphRun, mapping *IdentityMap) error {
	// Remap required Space-local object keys.
	for _, field := range flowgraphRunKeyFields(run) {
		mapped, err := remapObjectKey(mapping, *field)
		if err != nil {
			return err
		}
		*field = mapped
	}

	// Remap optional cluster_key only when the Cluster moves with the run.
	if run.ClusterKey != "" {
		if mapping == nil {
			run.ClusterKey = ""
		} else {
			run.ClusterKey = mapping.ObjectKeys[run.ClusterKey]
		}
	}
	return nil
}

// flowgraphPlacementKeys returns the Device and actor object keys that a
// Flowgraph's placement edges point at.
func flowgraphPlacementKeys(object *ObjectDescriptor) []string {
	var keys []string
	for index := 0; index+3 < len(object.GraphReferences); index += 4 {
		predicate := object.GraphReferences[index+1]
		if predicate != s4wave_flowgraph.DevicePlacementPredicate && predicate != s4wave_flowgraph.ActorPlacementPredicate {
			continue
		}
		keys = append(keys, strings.Trim(object.GraphReferences[index+2], "<>"))
	}
	return keys
}

func inspectCanvasState(ctx context.Context, object *ObjectDescriptor, state *s4wave_canvas.CanvasState) (*Inspection, error) {
	// Start a Canvas inspection for the supplied state.
	out := &Inspection{}
	if state == nil {
		return out, nil
	}

	// Collect Canvas node identities and their object references.
	for id, node := range state.GetNodes() {
		if id != "" {
			out.References = append(out.References, TypedReference{Kind: ReferenceCanvasNode, Value: id})
		}
		if node != nil && node.GetObjectKey() != "" {
			out.References = append(out.References, TypedReference{Kind: ReferenceObjectKey, Value: node.GetObjectKey()})
		}
	}

	// Require a live World to resolve Canvas graph dependencies.
	if object == nil || object.World == nil {
		return nil, errors.New("Canvas graph references require a live World")
	}

	// Resolve hidden Canvas graph links into typed references and dependencies.
	for _, link := range state.GetHiddenGraphLinks() {
		if link == nil {
			continue
		}
		for index, value := range []string{link.GetSubject(), link.GetPredicate(), link.GetObject(), link.GetLabel()} {
			if value == "" {
				continue
			}
			out.References = append(out.References, TypedReference{Kind: ReferenceGraphIRI, Value: value})
			if index == 1 {
				continue
			}
			key := strings.Trim(value, "<>")
			if key == "" {
				continue
			}
			objectState, found, err := object.World.GetObject(ctx, key)
			world.ReleaseObjectState(objectState)
			if err != nil {
				return nil, errors.Wrapf(err, "resolve Canvas graph reference %s", value)
			}
			if found {
				out.Dependencies = append(out.Dependencies, key)
			}
		}
	}
	return out, nil
}

// inspectObjectLayoutPayload collects the object keys embedded in a layout.
func inspectObjectLayoutPayload(layoutObject *s4wave_layout_world.ObjectLayout) (*Inspection, error) {
	// Start an ObjectLayout inspection when a layout model exists.
	out := &Inspection{}
	if layoutObject.GetLayoutModel().SizeVT() == 0 {
		return out, nil
	}

	// Inspect object references in the ObjectLayout borders.
	model := layoutObject.GetLayoutModel()
	for _, border := range model.GetBorders() {
		if border != nil {
			if err := inspectLayoutTabs(border.GetChildren(), out.AddReference); err != nil {
				return nil, err
			}
		}
	}

	// Inspect object references in the ObjectLayout root row.
	if err := inspectLayoutRow(model.GetLayout(), out.AddReference); err != nil {
		return nil, err
	}
	return out, nil
}

func inspectSecretPayload(secret *s4wave_secret.Secret) (*Inspection, error) {
	// Start a Secret envelope inspection when the payload exists.
	out := &Inspection{}
	if secret == nil {
		return out, nil
	}

	// Record the Secret envelope nested SharedObject identities: the id field
	// and the ref readers mount, which a valid envelope sets to the same id.
	if secret.GetNestedSharedObjectId() != "" {
		out.References = append(out.References, TypedReference{Kind: ReferenceNestedSharedObject, Value: secret.GetNestedSharedObjectId()})
	}
	if id := secret.GetRef().GetProviderResourceRef().GetId(); id != "" && id != secret.GetNestedSharedObjectId() {
		out.References = append(out.References, TypedReference{Kind: ReferenceNestedSharedObject, Value: id})
	}

	// Require and record the Secret envelope block-store reference.
	if ref := secret.GetRef(); ref.SizeVT() != 0 {
		if ref.GetBlockStoreId() == "" {
			return nil, errors.New("Secret envelope has an empty block-store identity")
		}
		out.References = append(out.References, TypedReference{Kind: ReferenceBlockStore, Value: ref.GetBlockStoreId()})
	} else if secret.GetNestedSharedObjectId() != "" {
		return nil, errors.New("Secret envelope has no SharedObject block-store reference")
	}
	return out, nil
}

func inspectDevicePayload(device *s4wave_device.Device) (*Inspection, error) {
	// Start a Device inspection when the payload exists.
	out := &Inspection{}
	if device == nil {
		return out, nil
	}

	// Disclose the Device peer identity as an external reference.
	if device.GetPeerId() != "" {
		out.References = append(out.References, TypedReference{Kind: ReferenceExternal, Value: device.GetPeerId()})
	}

	// Collect Device capability object links and external protocols.
	for _, capability := range device.GetCapabilities() {
		if capability == nil {
			continue
		}
		link := capability.GetLink()
		if link.GetObjectKey() != "" {
			out.References = append(out.References, TypedReference{Kind: ReferenceObjectKey, Value: link.GetObjectKey()})
		}
		if link.GetProtocolId() != "" {
			out.References = append(out.References, TypedReference{Kind: ReferenceExternal, Value: link.GetProtocolId()})
		}
	}
	return out, nil
}

func inspectTerminalPayload(terminal *s4wave_terminal.Terminal) (*Inspection, error) {
	// Start a Terminal inspection when the payload exists.
	out := &Inspection{}
	if terminal == nil {
		return out, nil
	}

	// Collect the Terminal device and SSH Host object references.
	if terminal.GetDeviceObjectKey() != "" {
		out.References = append(out.References, TypedReference{Kind: ReferenceObjectKey, Value: terminal.GetDeviceObjectKey()})
	}
	if terminal.GetSshHostObjectKey() != "" {
		out.References = append(out.References, TypedReference{Kind: ReferenceObjectKey, Value: terminal.GetSshHostObjectKey()})
	}

	// Disclose the Terminal device peer as an external reference.
	if terminal.GetDevicePeerId() != "" {
		out.References = append(out.References, TypedReference{Kind: ReferenceExternal, Value: terminal.GetDevicePeerId()})
	}
	return out, nil
}

// inspectCapabilityPayload collects the references of an object served by a
// Device capability: the Device and, when the capability is a placed Flowgraph
// node, the Flowgraph the capability ID references. Any other capability ID is
// disclosed as an external reference.
func inspectCapabilityPayload(deviceObjectKey, capabilityID string) *Inspection {
	// Reference the Device the capability runs on.
	out := &Inspection{}
	if deviceObjectKey != "" {
		out.References = append(out.References, TypedReference{Kind: ReferenceObjectKey, Value: deviceObjectKey})
	}

	// Reference the Flowgraph of a placed node, or disclose the capability.
	if capabilityID != "" {
		if flowgraphKey, _, ok := s4wave_flowgraph.ParseNodeCapabilityID(capabilityID); ok {
			out.References = append(out.References, TypedReference{Kind: ReferenceObjectKey, Value: flowgraphKey})
		} else {
			out.References = append(out.References, TypedReference{Kind: ReferenceExternal, Value: capabilityID})
		}
	}
	return out
}

// remapCapability remaps the Device object key and the Flowgraph inside a
// placed node's capability ID, in place.
func remapCapability(mapping *IdentityMap, deviceObjectKey, capabilityID *string) error {
	// Remap the Device the capability runs on.
	var err error
	*deviceObjectKey, err = remapObjectKey(mapping, *deviceObjectKey)
	if err != nil {
		return err
	}

	// Remap the Flowgraph referenced by a placed node's capability ID.
	if flowgraphKey, nodeID, ok := s4wave_flowgraph.ParseNodeCapabilityID(*capabilityID); ok {
		flowgraphKey, err = remapObjectKey(mapping, flowgraphKey)
		if err != nil {
			return err
		}
		*capabilityID = s4wave_flowgraph.NodeCapabilityID(flowgraphKey, nodeID)
	}
	return nil
}

func inspectAppConnectorPayload(conn *s4wave_appconnector.AppConnector) (*Inspection, error) {
	// Start an AppConnector inspection when the payload exists.
	out := &Inspection{}
	if conn == nil {
		return out, nil
	}

	// Disclose the application origin and reference the token Secret.
	if baseURL := conn.GetBaseUrl(); baseURL != "" {
		out.References = append(out.References, TypedReference{Kind: ReferenceExternal, Value: baseURL})
	}
	if key := conn.GetTokenSecretObjectKey(); key != "" {
		out.References = append(out.References, TypedReference{Kind: ReferenceObjectKey, Value: key})
	}
	return out, nil
}

func inspectSSHHostPayload(host *s4wave_sshhost.SshHost) (*Inspection, error) {
	// Start an SSH Host inspection when the payload exists.
	out := &Inspection{}
	if host == nil {
		return out, nil
	}

	// Disclose the SSH Host endpoint as an external reference.
	if hostName := host.GetEndpoint().GetHost(); hostName != "" {
		out.References = append(out.References, TypedReference{Kind: ReferenceExternal, Value: hostName})
	}

	// Collect the SSH Host credential Secret object references.
	creds := host.GetCredentials()
	for _, key := range []string{creds.GetPrivateKeySecretObjectKey(), creds.GetPasswordSecretObjectKey(), creds.GetPassphraseSecretObjectKey()} {
		if key != "" {
			out.References = append(out.References, TypedReference{Kind: ReferenceObjectKey, Value: key})
		}
	}

	// Disclose the peers that accepted SSH Host key pins.
	for _, pin := range host.GetHostKeyPins() {
		if pin != nil && pin.GetAcceptedByPeerId() != "" {
			out.References = append(out.References, TypedReference{Kind: ReferenceExternal, Value: pin.GetAcceptedByPeerId()})
		}
	}
	return out, nil
}

func inspectChatMessagePayload(message *s4wave_chat.ChatMessage) (*Inspection, error) {
	// Start a chat message inspection when the payload exists.
	out := &Inspection{}
	if message == nil {
		return out, nil
	}

	// Record the chat message reply object reference.
	if message.GetReplyToKey() != "" {
		out.References = append(out.References, TypedReference{Kind: ReferenceObjectKey, Value: message.GetReplyToKey()})
	}

	// Disclose the chat message sender as an external reference.
	if message.GetSenderPeerId() != "" {
		out.References = append(out.References, TypedReference{Kind: ReferenceExternal, Value: message.GetSenderPeerId()})
	}
	return out, nil
}

func inspectPayload[T any, PT block.Ptr[T]](ctx context.Context, object *ObjectDescriptor, label string) (*Inspection, error) {
	_, err := world.LookupObjectBody[T, PT](ctx, object.World, object.ObjectKey)
	if err != nil {
		return nil, errors.Wrap(err, "decode "+label+" payload")
	}
	return &Inspection{}, nil
}

func validateDecodedPayload(payload any, label string) error {
	if payload == nil {
		return errors.Wrapf(ErrPayloadSchemaRefused, "%s payload is missing", label)
	}
	if validator, ok := payload.(interface{ Validate() error }); ok {
		if err := validator.Validate(); err != nil {
			return errors.Wrap(err, "validate "+label+" payload")
		}
	}
	if validator, ok := payload.(interface{ Validate(bool) error }); ok {
		if err := validator.Validate(false); err != nil {
			return errors.Wrap(err, "validate "+label+" payload")
		}
	}
	return nil
}

func rewritePayload[T any, PT block.Ptr[T]](ctx context.Context, object *ObjectDescriptor, mapping *IdentityMap, label string) (*RewriteResult, error) {
	// Decode and require the registered payload before rewriting it.
	payload, err := world.LookupObjectBody[T, PT](ctx, object.World, object.ObjectKey)
	if err != nil {
		return nil, errors.Wrap(err, "decode "+label+" payload")
	}
	if payload == nil {
		return nil, errors.Wrapf(ErrPayloadSchemaRefused, "%s payload is missing", label)
	}

	// Serialize the registered payload for the migration result.
	data, err := payload.MarshalVT()
	if err != nil {
		return nil, errors.Wrap(err, "marshal "+label+" payload")
	}
	return &RewriteResult{Payload: data, GraphReferences: mappedGraphReferences(object, mapping)}, nil
}

func mappedGraphReferences(object *ObjectDescriptor, mapping *IdentityMap) []string {
	if object == nil {
		return nil
	}
	out := make([]string, 0, len(object.GraphReferences))
	for index, value := range object.GraphReferences {
		if value == "" || index%4 == 1 {
			out = append(out, value)
			continue
		}
		out = append(out, mapGraphReference(mapping, value))
	}
	return out
}

func mapGraphReference(mapping *IdentityMap, value string) string {
	if value == "" || mapping == nil {
		return value
	}
	if mapped := mapping.MapGraphIRI(value); mapped != value {
		return mapped
	}
	if strings.HasPrefix(value, "<") && strings.HasSuffix(value, ">") {
		if mapped := mapping.MapGraphIRI(strings.TrimSuffix(strings.TrimPrefix(value, "<"), ">")); mapped != strings.TrimSuffix(strings.TrimPrefix(value, "<"), ">") {
			return "<" + mapped + ">"
		}
	}
	return value
}

func remapObjectKey(mapping *IdentityMap, value string) (string, error) {
	if value == "" {
		return "", nil
	}
	if mapping == nil || mapping.ObjectKeys[value] == "" {
		return "", errors.Errorf("unmapped Space-local object key %s", value)
	}
	return mapping.ObjectKeys[value], nil
}

func remapObjectPath(mapping *IdentityMap, value string) (string, error) {
	// Preserve an empty object path without requiring a mapping.
	if value == "" {
		return value, nil
	}

	// Remap the object key while retaining the path suffix.
	trimmed := strings.TrimPrefix(value, "/")
	parts := strings.SplitN(trimmed, "/-/", 2)
	key, err := remapObjectKey(mapping, parts[0])
	if err != nil {
		return "", err
	}
	if len(parts) == 1 {
		return "/" + key, nil
	}
	return "/" + key + "/-/" + parts[1], nil
}

func rewriteSpaceSettings(ctx context.Context, object *ObjectDescriptor, mapping *IdentityMap) (*RewriteResult, error) {
	// Decode and require the SpaceSettings payload for rewriting.
	settings, err := world.LookupObjectBody[space_world.SpaceSettings](ctx, object.World, object.ObjectKey)
	if err != nil {
		return nil, errors.Wrap(err, "decode SpaceSettings payload")
	}
	if settings == nil {
		return nil, errors.Wrap(ErrPayloadSchemaRefused, "SpaceSettings payload is missing")
	}

	// Remap the SpaceSettings index path to the destination object.
	if settings.GetIndexPath() != "" {
		mapped, err := remapObjectPath(mapping, settings.GetIndexPath())
		if err != nil {
			return nil, err
		}
		settings.IndexPath = mapped
	}

	// Serialize the rewritten SpaceSettings payload.
	data, err := settings.MarshalVT()
	if err != nil {
		return nil, errors.Wrap(err, "marshal SpaceSettings payload")
	}
	return &RewriteResult{Payload: data}, nil
}

func rewriteCanvas(ctx context.Context, object *ObjectDescriptor, mapping *IdentityMap) (*RewriteResult, error) {
	// Decode and require the Canvas payload for rewriting.
	state, err := s4wave_canvas.LookupCanvasState(ctx, object.World, object.ObjectKey)
	if err != nil {
		return nil, errors.Wrap(err, "decode Canvas payload")
	}
	if state == nil {
		return nil, errors.Wrap(ErrPayloadSchemaRefused, "Canvas payload is missing")
	}

	// Remap the object keys referenced by Canvas nodes.
	for _, node := range state.GetNodes() {
		if node == nil || node.GetObjectKey() == "" {
			continue
		}
		mapped, err := remapObjectKey(mapping, node.GetObjectKey())
		if err != nil {
			return nil, err
		}
		node.ObjectKey = mapped
	}

	// Remap Canvas node identities, layout metadata, and edge endpoints.
	if len(mapping.CanvasNodes) != 0 {
		nodes := make(map[string]*s4wave_canvas.CanvasNode, len(state.GetNodes()))
		for id, node := range state.GetNodes() {
			mappedID := id
			if mapped := mapping.CanvasNodes[id]; mapped != "" {
				mappedID = mapped
			}
			if node != nil {
				node.Id = mappedID
			}
			nodes[mappedID] = node
		}
		state.Nodes = nodes
		if len(state.GetLayoutMetadata()) != 0 {
			metadata := make(map[string]*s4wave_canvas.CanvasLayoutMetadata, len(state.GetLayoutMetadata()))
			for id, value := range state.GetLayoutMetadata() {
				mappedID := id
				if mapped := mapping.CanvasNodes[id]; mapped != "" {
					mappedID = mapped
				}
				metadata[mappedID] = value
			}
			state.LayoutMetadata = metadata
		}
		for _, edge := range state.GetEdges() {
			if edge == nil {
				continue
			}
			if mapped := mapping.CanvasNodes[edge.GetSourceNodeId()]; mapped != "" {
				edge.SourceNodeId = mapped
			}
			if mapped := mapping.CanvasNodes[edge.GetTargetNodeId()]; mapped != "" {
				edge.TargetNodeId = mapped
			}
		}
	}

	// Remap hidden Canvas graph links to destination identities.
	for _, link := range state.GetHiddenGraphLinks() {
		if link == nil {
			continue
		}
		link.Subject = mapGraphReference(mapping, link.GetSubject())
		link.Object = mapGraphReference(mapping, link.GetObject())
		link.Label = mapGraphReference(mapping, link.GetLabel())
	}

	// Migration rewrites use the logical CanvasState transport payload. Durable
	// Canvas objects use CanvasStorage and must be created through WriteCanvasState.
	data, err := state.MarshalVT()
	if err != nil {
		return nil, errors.Wrap(err, "marshal Canvas payload")
	}

	// Inspect the rewritten Canvas references for the migration result.
	inspection, err := inspectCanvasState(ctx, object, state)
	if err != nil {
		return nil, err
	}
	return &RewriteResult{Payload: data, References: inspection.References, GraphReferences: mappedGraphReferences(object, mapping)}, nil
}

func rewriteObjectLayout(ctx context.Context, object *ObjectDescriptor, mapping *IdentityMap) (*RewriteResult, error) {
	// Decode and require the ObjectLayout payload for rewriting.
	layoutObject, err := world.LookupObjectBody[s4wave_layout_world.ObjectLayout](ctx, object.World, object.ObjectKey)
	if err != nil {
		return nil, errors.Wrap(err, "decode ObjectLayout payload")
	}
	if layoutObject == nil {
		return nil, errors.Wrap(ErrPayloadSchemaRefused, "ObjectLayout payload is missing")
	}

	// Remap object references in ObjectLayout borders and rows.
	model := layoutObject.GetLayoutModel()
	if model != nil {
		for _, border := range model.GetBorders() {
			if border != nil {
				if err := rewriteLayoutTabs(border.GetChildren(), mapping); err != nil {
					return nil, err
				}
			}
		}
		if err := rewriteLayoutRow(model.GetLayout(), mapping); err != nil {
			return nil, err
		}
	}

	// Serialize the rewritten ObjectLayout payload.
	data, err := layoutObject.MarshalVT()
	if err != nil {
		return nil, errors.Wrap(err, "marshal ObjectLayout payload")
	}

	// Inspect the rewritten ObjectLayout references.
	inspection, err := inspectObjectLayoutPayload(layoutObject)
	if err != nil {
		return nil, err
	}
	return &RewriteResult{Payload: data, References: inspection.References}, nil
}

func rewriteLayoutRow(row *s4wave_layout.RowDef, mapping *IdentityMap) error {
	if row == nil {
		return nil
	}
	for _, child := range row.GetChildren() {
		if child == nil {
			continue
		}
		if nested := child.GetRow(); nested != nil {
			if err := rewriteLayoutRow(nested, mapping); err != nil {
				return err
			}
		}
		if tabs := child.GetTabSet(); tabs != nil {
			if err := rewriteLayoutTabs(tabs.GetChildren(), mapping); err != nil {
				return err
			}
		}
	}
	return nil
}

func rewriteLayoutTabs(tabs []*s4wave_layout.TabDef, mapping *IdentityMap) error {
	for _, tab := range tabs {
		if tab == nil || len(tab.GetData()) == 0 {
			continue
		}
		payload := s4wave_layout_world.NewObjectLayoutTab("", nil, "")
		if err := payload.UnmarshalVT(tab.GetData()); err != nil {
			return errors.Wrap(err, "decode ObjectLayout tab payload")
		}
		if worldInfo := payload.GetObjectInfo().GetWorldObjectInfo(); worldInfo.GetObjectKey() != "" {
			mapped, err := remapObjectKey(mapping, worldInfo.GetObjectKey())
			if err != nil {
				return err
			}
			worldInfo.ObjectKey = mapped
		}
		data, err := payload.MarshalVT()
		if err != nil {
			return errors.Wrap(err, "marshal ObjectLayout tab payload")
		}
		tab.Data = data
	}
	return nil
}

func rewriteSecret(ctx context.Context, object *ObjectDescriptor, mapping *IdentityMap) (*RewriteResult, error) {
	// Decode and require the Secret envelope for rewriting.
	secret, err := world.LookupObjectBody[s4wave_secret.Secret](ctx, object.World, object.ObjectKey)
	if err != nil {
		return nil, errors.Wrap(err, "decode Secret envelope")
	}
	if secret == nil {
		return nil, errors.Wrap(ErrPayloadSchemaRefused, "Secret envelope is missing")
	}

	// Remap the Secret envelope nested SharedObject identity.
	if secret.NestedSharedObjectId != "" {
		mapped := mapping.NestedSharedObjects[secret.NestedSharedObjectId]
		if mapped == "" {
			return nil, errors.Errorf("unmapped nested SharedObject identity %s", secret.NestedSharedObjectId)
		}
		secret.NestedSharedObjectId = mapped
	}

	// Remap the nested SharedObject identity the ref references, which readers
	// and delete mount, with the same mapping as the id field.
	if prr := secret.GetRef().GetProviderResourceRef(); prr.GetId() != "" {
		mapped := mapping.NestedSharedObjects[prr.GetId()]
		if mapped == "" {
			return nil, errors.Errorf("unmapped nested SharedObject identity %s", prr.GetId())
		}
		prr.Id = mapped
	}

	// Remap the Secret envelope block-store identity.
	if secret.GetRef().SizeVT() != 0 {
		mapped := mapping.BlockStoreIDs[secret.Ref.GetBlockStoreId()]
		if mapped == "" {
			return nil, errors.Errorf("unmapped block-store identity %s", secret.Ref.GetBlockStoreId())
		}
		secret.Ref.BlockStoreId = mapped
	}

	// Serialize the rewritten Secret envelope.
	data, err := secret.MarshalVT()
	if err != nil {
		return nil, errors.Wrap(err, "marshal Secret envelope")
	}

	// Inspect the rewritten Secret envelope references.
	inspection, err := inspectSecretPayload(secret)
	if err != nil {
		return nil, err
	}
	return &RewriteResult{Payload: data, References: inspection.References}, nil
}

func rewriteDevice(ctx context.Context, object *ObjectDescriptor, mapping *IdentityMap) (*RewriteResult, error) {
	// Decode and require the Device payload for rewriting.
	device, err := world.LookupObjectBody[s4wave_device.Device](ctx, object.World, object.ObjectKey)
	if err != nil {
		return nil, errors.Wrap(err, "decode Device payload")
	}
	if device == nil {
		return nil, errors.Wrap(ErrPayloadSchemaRefused, "Device payload is missing")
	}

	// Remap object links in Device capabilities.
	for _, capability := range device.GetCapabilities() {
		if capability.GetLink().GetObjectKey() == "" {
			continue
		}
		mapped, err := remapObjectKey(mapping, capability.GetLink().GetObjectKey())
		if err != nil {
			return nil, err
		}
		capability.Link.ObjectKey = mapped
	}

	// Serialize the rewritten Device payload.
	data, err := device.MarshalVT()
	if err != nil {
		return nil, errors.Wrap(err, "marshal Device payload")
	}

	// Inspect the rewritten Device references.
	inspection, err := inspectDevicePayload(device)
	if err != nil {
		return nil, err
	}
	return &RewriteResult{Payload: data, References: inspection.References}, nil
}

func rewriteFlowgraph(ctx context.Context, object *ObjectDescriptor, mapping *IdentityMap) (*RewriteResult, error) {
	// Decode and require the Flowgraph payload for rewriting.
	graph, err := world.LookupObjectBody[s4wave_flowgraph.Flowgraph](ctx, object.World, object.ObjectKey)
	if err != nil {
		return nil, errors.Wrap(err, "decode Flowgraph payload")
	}
	if graph == nil {
		return nil, errors.Wrap(ErrPayloadSchemaRefused, "Flowgraph payload is missing")
	}

	// Remap each node's bound object and the object keys and block stores in
	// each Step Target.
	for _, node := range graph.GetNodes() {
		if node.GetObjectKey() != "" {
			mapped, err := remapObjectKey(mapping, node.GetObjectKey())
			if err != nil {
				return nil, err
			}
			node.ObjectKey = mapped
		}
		target := node.GetStep().GetTarget()
		for _, input := range target.GetInputs() {
			worldObject := input.GetWorldObject()
			if worldObject.GetObjectKey() == "" {
				continue
			}
			mapped, err := remapObjectKey(mapping, worldObject.GetObjectKey())
			if err != nil {
				return nil, err
			}
			worldObject.ObjectKey = mapped
		}
		if err := rewriteForgeValues(flowgraphTargetValues(target), mapping); err != nil {
			return nil, err
		}
	}

	// Serialize the rewritten Flowgraph payload.
	data, err := graph.MarshalVT()
	if err != nil {
		return nil, errors.Wrap(err, "marshal Flowgraph payload")
	}

	// Report the rewritten references, including the remapped placement destinations.
	out := inspectFlowgraphTargets(graph)
	for _, key := range flowgraphPlacementKeys(object) {
		mapped, err := remapObjectKey(mapping, key)
		if err != nil {
			return nil, err
		}
		out.AddReference(ReferenceObjectKey, mapped)
	}
	return &RewriteResult{Payload: data, References: out.References, GraphReferences: mappedGraphReferences(object, mapping)}, nil
}

func rewriteFlowgraphRun(ctx context.Context, object *ObjectDescriptor, mapping *IdentityMap) (*RewriteResult, error) {
	return rewriteForgePayload[s4wave_flowgraph.FlowgraphRun](ctx, object, mapping, "Flowgraph run", rewriteFlowgraphRunFields, inspectFlowgraphRunFields)
}

func rewriteTerminal(ctx context.Context, object *ObjectDescriptor, mapping *IdentityMap) (*RewriteResult, error) {
	// Decode and require the Terminal payload for rewriting.
	terminal, err := world.LookupObjectBody[s4wave_terminal.Terminal](ctx, object.World, object.ObjectKey)
	if err != nil {
		return nil, errors.Wrap(err, "decode Terminal payload")
	}
	if terminal == nil {
		return nil, errors.Wrap(ErrPayloadSchemaRefused, "Terminal payload is missing")
	}

	// Remap the Terminal device object reference.
	if terminal.DeviceObjectKey != "" {
		terminal.DeviceObjectKey, err = remapObjectKey(mapping, terminal.DeviceObjectKey)
		if err != nil {
			return nil, err
		}
	}

	// Remap the Terminal SSH Host object reference.
	if terminal.SshHostObjectKey != "" {
		terminal.SshHostObjectKey, err = remapObjectKey(mapping, terminal.SshHostObjectKey)
		if err != nil {
			return nil, err
		}
	}

	// Serialize the rewritten Terminal payload.
	data, err := terminal.MarshalVT()
	if err != nil {
		return nil, errors.Wrap(err, "marshal Terminal payload")
	}

	// Inspect the rewritten Terminal references.
	inspection, err := inspectTerminalPayload(terminal)
	if err != nil {
		return nil, err
	}
	return &RewriteResult{Payload: data, References: inspection.References}, nil
}

func rewriteAppConnector(ctx context.Context, object *ObjectDescriptor, mapping *IdentityMap) (*RewriteResult, error) {
	// Decode and require the AppConnector payload for rewriting.
	conn, err := world.LookupObjectBody[s4wave_appconnector.AppConnector](ctx, object.World, object.ObjectKey)
	if err != nil {
		return nil, errors.Wrap(err, "decode AppConnector payload")
	}
	if conn == nil {
		return nil, errors.Wrap(ErrPayloadSchemaRefused, "AppConnector payload is missing")
	}

	// Remap the token Secret object key.
	if conn.TokenSecretObjectKey != "" {
		conn.TokenSecretObjectKey, err = remapObjectKey(mapping, conn.TokenSecretObjectKey)
		if err != nil {
			return nil, err
		}
	}

	// Serialize the rewritten AppConnector payload.
	data, err := conn.MarshalVT()
	if err != nil {
		return nil, errors.Wrap(err, "marshal AppConnector payload")
	}

	// Inspect the rewritten AppConnector references.
	inspection, err := inspectAppConnectorPayload(conn)
	if err != nil {
		return nil, err
	}
	return &RewriteResult{Payload: data, References: inspection.References}, nil
}

func rewriteAppSnapshot(ctx context.Context, object *ObjectDescriptor, mapping *IdentityMap) (*RewriteResult, error) {
	// Decode and require the AppSnapshot payload for rewriting.
	snapshot, err := world.LookupObjectBody[s4wave_appconnector.AppSnapshot](ctx, object.World, object.ObjectKey)
	if err != nil {
		return nil, errors.Wrap(err, "decode AppSnapshot payload")
	}
	if snapshot == nil {
		return nil, errors.Wrap(ErrPayloadSchemaRefused, "AppSnapshot payload is missing")
	}

	// Carry the snapshot over unchanged: it references nothing.
	data, err := snapshot.MarshalVT()
	if err != nil {
		return nil, errors.Wrap(err, "marshal AppSnapshot payload")
	}
	return &RewriteResult{Payload: data}, nil
}

func rewriteCamera(ctx context.Context, object *ObjectDescriptor, mapping *IdentityMap) (*RewriteResult, error) {
	// Decode and require the Camera payload for rewriting.
	camera, err := world.LookupObjectBody[s4wave_camera.Camera](ctx, object.World, object.ObjectKey)
	if err != nil {
		return nil, errors.Wrap(err, "decode Camera payload")
	}
	if camera == nil {
		return nil, errors.Wrap(ErrPayloadSchemaRefused, "Camera payload is missing")
	}

	// Remap the Device and the Flowgraph inside a placed node's capability ID.
	if err := remapCapability(mapping, &camera.DeviceObjectKey, &camera.CapabilityId); err != nil {
		return nil, err
	}

	// Serialize the rewritten Camera payload with its references.
	data, err := camera.MarshalVT()
	if err != nil {
		return nil, errors.Wrap(err, "marshal Camera payload")
	}
	return &RewriteResult{Payload: data, References: inspectCapabilityPayload(camera.DeviceObjectKey, camera.CapabilityId).References}, nil
}

func rewriteDisplay(ctx context.Context, object *ObjectDescriptor, mapping *IdentityMap) (*RewriteResult, error) {
	// Decode and require the Display payload for rewriting.
	display, err := world.LookupObjectBody[s4wave_display.Display](ctx, object.World, object.ObjectKey)
	if err != nil {
		return nil, errors.Wrap(err, "decode Display payload")
	}
	if display == nil {
		return nil, errors.Wrap(ErrPayloadSchemaRefused, "Display payload is missing")
	}

	// Remap the Device and the Flowgraph inside a placed node's capability ID.
	if err := remapCapability(mapping, &display.DeviceObjectKey, &display.CapabilityId); err != nil {
		return nil, err
	}

	// Serialize the rewritten Display payload with its references.
	data, err := display.MarshalVT()
	if err != nil {
		return nil, errors.Wrap(err, "marshal Display payload")
	}
	return &RewriteResult{Payload: data, References: inspectCapabilityPayload(display.DeviceObjectKey, display.CapabilityId).References}, nil
}

func rewriteSSHHost(ctx context.Context, object *ObjectDescriptor, mapping *IdentityMap) (*RewriteResult, error) {
	// Decode and require the SSH Host payload for rewriting.
	host, err := world.LookupObjectBody[s4wave_sshhost.SshHost](ctx, object.World, object.ObjectKey)
	if err != nil {
		return nil, errors.Wrap(err, "decode SSH Host payload")
	}
	if host == nil {
		return nil, errors.Wrap(ErrPayloadSchemaRefused, "SSH Host payload is missing")
	}

	// Remap the Secret object keys used by SSH Host credentials.
	if creds := host.GetCredentials(); creds.SizeVT() != 0 {
		for _, key := range []*string{&creds.PrivateKeySecretObjectKey, &creds.PasswordSecretObjectKey, &creds.PassphraseSecretObjectKey} {
			if *key == "" {
				continue
			}
			mapped, err := remapObjectKey(mapping, *key)
			if err != nil {
				return nil, err
			}
			*key = mapped
		}
	}

	// Serialize the rewritten SSH Host payload.
	data, err := host.MarshalVT()
	if err != nil {
		return nil, errors.Wrap(err, "marshal SSH Host payload")
	}

	// Inspect the rewritten SSH Host references.
	inspection, err := inspectSSHHostPayload(host)
	if err != nil {
		return nil, err
	}
	return &RewriteResult{Payload: data, References: inspection.References}, nil
}

func rewriteChatMessage(ctx context.Context, object *ObjectDescriptor, mapping *IdentityMap) (*RewriteResult, error) {
	// Decode and require the chat message payload for rewriting.
	message, err := world.LookupObjectBody[s4wave_chat.ChatMessage](ctx, object.World, object.ObjectKey)
	if err != nil {
		return nil, errors.Wrap(err, "decode chat message payload")
	}
	if message == nil {
		return nil, errors.Wrap(ErrPayloadSchemaRefused, "chat message payload is missing")
	}

	// Remap the chat message reply object reference.
	if message.ReplyToKey != "" {
		message.ReplyToKey, err = remapObjectKey(mapping, message.ReplyToKey)
		if err != nil {
			return nil, err
		}
	}

	// Serialize the rewritten chat message payload.
	data, err := message.MarshalVT()
	if err != nil {
		return nil, errors.Wrap(err, "marshal chat message payload")
	}

	// Inspect the rewritten chat message references.
	inspection, err := inspectChatMessagePayload(message)
	if err != nil {
		return nil, err
	}
	return &RewriteResult{Payload: data, References: inspection.References}, nil
}

func decodeForgePayload[T any, PT block.Ptr[T]](ctx context.Context, object *ObjectDescriptor, label string) (PT, error) {
	payload, err := world.LookupObjectBody[T, PT](ctx, object.World, object.ObjectKey)
	if err != nil {
		return payload, errors.Wrap(err, "decode "+label+" payload")
	}
	if payload == nil {
		return payload, errors.Wrapf(ErrPayloadSchemaRefused, "%s payload is missing", label)
	}
	return payload, nil
}

// inspectForgePayload decodes a payload and collects its schema references.
func inspectForgePayload[T any, PT block.Ptr[T]](
	ctx context.Context,
	object *ObjectDescriptor,
	label string,
	inspect func(PT, func(ReferenceKind, string)) error,
) (*Inspection, error) {
	// Decode the Forge payload before inspecting its references.
	payload, err := decodeForgePayload[T, PT](ctx, object, label)
	if err != nil {
		return nil, err
	}

	// Collect the references declared by the Forge payload inspector.
	out := &Inspection{}
	if inspect != nil {
		if err := inspect(payload, out.AddReference); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// rewriteForgePayload rewrites a payload and collects its resulting schema references.
func rewriteForgePayload[T any, PT block.Ptr[T]](
	ctx context.Context,
	object *ObjectDescriptor,
	mapping *IdentityMap,
	label string,
	rewrite func(PT, *IdentityMap) error,
	inspect func(PT, func(ReferenceKind, string)) error,
) (*RewriteResult, error) {
	// Decode the Forge payload before rewriting its references.
	payload, err := decodeForgePayload[T, PT](ctx, object, label)
	if err != nil {
		return nil, err
	}

	// Apply the Forge payload reference rewriter when supplied.
	if rewrite != nil {
		if err := rewrite(payload, mapping); err != nil {
			return nil, err
		}
	}

	// Serialize the rewritten Forge payload.
	data, err := payload.MarshalVT()
	if err != nil {
		return nil, errors.Wrap(err, "marshal "+label+" payload")
	}

	// Inspect the rewritten Forge payload references.
	out := &Inspection{}
	if inspect != nil {
		if err := inspect(payload, out.AddReference); err != nil {
			return nil, err
		}
	}
	return &RewriteResult{Payload: data, References: out.References, GraphReferences: mappedGraphReferences(object, mapping)}, nil
}

// inspectForgeValueSet emits references in input order followed by output order.
func inspectForgeValueSet(addReference func(ReferenceKind, string), set *forge_target.ValueSet) {
	if set == nil {
		return
	}
	inspectForgeValues(addReference, set.GetInputs())
	inspectForgeValues(addReference, set.GetOutputs())
}

// inspectForgeValues emits the block stores and object keys embedded in values.
func inspectForgeValues(addReference func(ReferenceKind, string), values []*forge_value.Value) {
	// Visit each value's bucket and snapshot references in payload order.
	for _, value := range values {
		if value == nil {
			continue
		}
		if ref := value.GetBucketRef(); ref.SizeVT() != 0 {
			addReference(ReferenceBlockStore, ref.GetBucketId())
		}
		if snapshot := value.GetWorldObjectSnapshot(); snapshot.SizeVT() != 0 {
			addReference(ReferenceObjectKey, snapshot.GetKey())
			addReference(ReferenceObjectKey, snapshot.GetObjectParent())
			if root := snapshot.GetRootRef(); root.SizeVT() != 0 {
				addReference(ReferenceBlockStore, root.GetBucketId())
			}
		}
	}
}

func remapForgeBlockStoreID(mapping *IdentityMap, value *string) error {
	if value == nil || *value == "" {
		return nil
	}
	if mapping == nil || mapping.BlockStoreIDs[*value] == "" {
		return errors.Errorf("unmapped block-store identity %s", *value)
	}
	*value = mapping.BlockStoreIDs[*value]
	return nil
}

func rewriteForgeValueSet(set *forge_target.ValueSet, mapping *IdentityMap) error {
	if set == nil {
		return nil
	}
	if err := rewriteForgeValues(set.GetInputs(), mapping); err != nil {
		return err
	}
	return rewriteForgeValues(set.GetOutputs(), mapping)
}

func rewriteForgeValues(values []*forge_value.Value, mapping *IdentityMap) error {
	for _, value := range values {
		if value == nil {
			continue
		}
		if ref := value.GetBucketRef(); ref.SizeVT() != 0 {
			if err := remapForgeBlockStoreID(mapping, &ref.BucketId); err != nil {
				return err
			}
		}
		if snapshot := value.GetWorldObjectSnapshot(); snapshot.SizeVT() != 0 {
			if snapshot.GetKey() != "" {
				mapped, err := remapObjectKey(mapping, snapshot.GetKey())
				if err != nil {
					return err
				}
				snapshot.Key = mapped
			}
			if snapshot.GetObjectParent() != "" {
				mapped, err := remapObjectKey(mapping, snapshot.GetObjectParent())
				if err != nil {
					return err
				}
				snapshot.ObjectParent = mapped
			}
			if root := snapshot.GetRootRef(); root.SizeVT() != 0 {
				if err := remapForgeBlockStoreID(mapping, &root.BucketId); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func decodeKV(ctx context.Context, object *ObjectDescriptor) (*kvtx_block.KeyValueStore, error) {
	// Decode the KV store payload from its World object.
	payload, err := world.LookupObjectBody[kvtx_block.KeyValueStore](ctx, object.World, object.ObjectKey)
	if err != nil {
		return nil, errors.Wrap(err, "decode KV store payload")
	}

	// Validate the decoded KV store schema and implementation.
	if err := validateDecodedPayload(payload, "KV store"); err != nil {
		return nil, err
	}
	switch payload.GetImplType() {
	case kvtx_block.KVImplType_KV_IMPL_TYPE_IAVL, kvtx_block.KVImplType_KV_IMPL_TYPE_OKRA:
		// Both implementations permit an empty root for a newly initialized
		// store. The decoded enum still proves this payload is a real KV
		// payload.
	default:
		return nil, errors.New("KV store payload has unknown implementation")
	}
	return payload, nil
}

func inspectKV(ctx context.Context, object *ObjectDescriptor) (*Inspection, error) {
	_, err := decodeKV(ctx, object)
	return &Inspection{}, err
}

func rewriteKV(ctx context.Context, object *ObjectDescriptor, mapping *IdentityMap) (*RewriteResult, error) {
	// Decode the KV store payload before serialization.
	payload, err := decodeKV(ctx, object)
	if err != nil {
		return nil, err
	}

	// Serialize the KV store payload for the migration result.
	data, err := payload.MarshalVT()
	if err != nil {
		return nil, errors.Wrap(err, "marshal KV store payload")
	}
	return &RewriteResult{Payload: data, GraphReferences: mappedGraphReferences(object, mapping)}, nil
}

func inspectChatChannel(ctx context.Context, object *ObjectDescriptor) (*Inspection, error) {
	return inspectPayload[s4wave_chat.ChatChannel](ctx, object, "chat channel")
}

func rewriteChatChannel(ctx context.Context, object *ObjectDescriptor, mapping *IdentityMap) (*RewriteResult, error) {
	return rewritePayload[s4wave_chat.ChatChannel](ctx, object, mapping, "chat channel")
}

func inspectUnixFS(ctx context.Context, object *ObjectDescriptor) (*Inspection, error) {
	return inspectPayload[unixfs_block.FSNode](ctx, object, "UnixFS")
}

func rewriteUnixFS(ctx context.Context, object *ObjectDescriptor, mapping *IdentityMap) (*RewriteResult, error) {
	return rewritePayload[unixfs_block.FSNode](ctx, object, mapping, "UnixFS")
}

func inspectGitRepo(ctx context.Context, object *ObjectDescriptor) (*Inspection, error) {
	return inspectPayload[git_block.Repo](ctx, object, "Git repository")
}

func rewriteGitRepo(ctx context.Context, object *ObjectDescriptor, mapping *IdentityMap) (*RewriteResult, error) {
	return rewritePayload[git_block.Repo](ctx, object, mapping, "Git repository")
}

func inspectGitWorktree(ctx context.Context, object *ObjectDescriptor) (*Inspection, error) {
	// Decode the Git worktree payload before inspecting graph references.
	_, err := world.LookupObjectBody[git_world.Worktree](ctx, object.World, object.ObjectKey)
	if err != nil {
		return nil, errors.Wrap(err, "decode Git worktree payload")
	}

	// Start an inspection for the Git worktree descriptor.
	out := &Inspection{}
	if object == nil {
		return out, nil
	}

	// Collect Git repository and workdir object keys from graph quads.
	for index := 0; index+3 < len(object.GraphReferences); index += 4 {
		predicate := object.GraphReferences[index+1]
		if predicate != git_world.GitRepoPred && predicate != git_world.GitWorktreeWorkdirPred {
			continue
		}
		key := strings.Trim(object.GraphReferences[index+2], "<>")
		if key != "" {
			out.References = append(out.References, TypedReference{Kind: ReferenceObjectKey, Value: key})
		}
	}
	return out, nil
}

func rewriteGitWorktree(ctx context.Context, object *ObjectDescriptor, mapping *IdentityMap) (*RewriteResult, error) {
	// Decode and require the Git worktree payload for rewriting.
	payload, err := world.LookupObjectBody[git_world.Worktree](ctx, object.World, object.ObjectKey)
	if err != nil {
		return nil, errors.Wrap(err, "decode Git worktree payload")
	}
	if payload == nil {
		return nil, errors.Wrap(ErrPayloadSchemaRefused, "Git worktree payload is missing")
	}

	// Serialize the Git worktree payload for the migration result.
	data, err := payload.MarshalVT()
	if err != nil {
		return nil, errors.Wrap(err, "marshal Git worktree payload")
	}

	// Inspect Git worktree references before applying destination mappings.
	inspection, err := inspectGitWorktree(ctx, object)
	if err != nil {
		return nil, err
	}

	// Remap Git worktree object references to destination keys.
	references := make([]TypedReference, 0, len(inspection.References))
	for _, reference := range inspection.References {
		mapped := reference.Value
		if reference.Kind == ReferenceObjectKey {
			mapped, err = remapObjectKey(mapping, reference.Value)
			if err != nil {
				return nil, err
			}
		}
		references = append(references, TypedReference{Kind: reference.Kind, Value: mapped})
	}
	return &RewriteResult{Payload: data, References: references, GraphReferences: mappedGraphReferences(object, mapping)}, nil
}

// inspectForgeClusterFields emits the cluster peer identity.
func inspectForgeClusterFields(payload *forge_cluster.Cluster, addReference func(ReferenceKind, string)) error {
	addReference(ReferenceExternal, payload.GetPeerId())
	return nil
}

// inspectForgeJobFields accepts a job with no embedded migration references.
func inspectForgeJobFields(*forge_job.Job, func(ReferenceKind, string)) error {
	return nil
}

// inspectForgeTaskFields emits the task peer and value references.
func inspectForgeTaskFields(payload *forge_task.Task, addReference func(ReferenceKind, string)) error {
	addReference(ReferenceExternal, payload.GetPeerId())
	inspectForgeValueSet(addReference, payload.GetValueSet())
	return nil
}

// inspectForgePassFields emits pass and execution identities in payload order.
func inspectForgePassFields(payload *forge_pass.Pass, addReference func(ReferenceKind, string)) error {
	// Emit the pass peer and values before its execution references.
	addReference(ReferenceExternal, payload.GetPeerId())
	inspectForgeValueSet(addReference, payload.GetValueSet())

	// Emit each execution's object key, peer and value references.
	for _, execution := range payload.GetExecStates() {
		if execution == nil {
			continue
		}
		addReference(ReferenceObjectKey, execution.GetObjectKey())
		addReference(ReferenceExternal, execution.GetPeerId())
		inspectForgeValueSet(addReference, execution.GetValueSet())
	}
	return nil
}

// inspectForgeExecutionFields emits the execution peer and value references.
func inspectForgeExecutionFields(payload *forge_execution.Execution, addReference func(ReferenceKind, string)) error {
	addReference(ReferenceExternal, payload.GetPeerId())
	inspectForgeValueSet(addReference, payload.GetValueSet())
	return nil
}

// inspectForgeWorkerFields accepts a worker with no embedded migration references.
func inspectForgeWorkerFields(*forge_worker.Worker, func(ReferenceKind, string)) error {
	return nil
}

// inspectForgeDashboardFields accepts a dashboard with no embedded migration references.
func inspectForgeDashboardFields(*forge_dashboard.ForgeDashboard, func(ReferenceKind, string)) error {
	return nil
}

func rewriteForgeTaskFields(payload *forge_task.Task, mapping *IdentityMap) error {
	return rewriteForgeValueSet(payload.GetValueSet(), mapping)
}

func rewriteForgePassFields(payload *forge_pass.Pass, mapping *IdentityMap) error {
	if err := rewriteForgeValueSet(payload.GetValueSet(), mapping); err != nil {
		return err
	}
	for _, execution := range payload.GetExecStates() {
		if execution == nil {
			continue
		}
		if execution.GetObjectKey() != "" {
			mapped, err := remapObjectKey(mapping, execution.GetObjectKey())
			if err != nil {
				return err
			}
			execution.ObjectKey = mapped
		}
		if err := rewriteForgeValueSet(execution.GetValueSet(), mapping); err != nil {
			return err
		}
	}
	return nil
}

func rewriteForgeExecutionFields(payload *forge_execution.Execution, mapping *IdentityMap) error {
	return rewriteForgeValueSet(payload.GetValueSet(), mapping)
}

func inspectForgeCluster(ctx context.Context, object *ObjectDescriptor) (*Inspection, error) {
	return inspectForgePayload[forge_cluster.Cluster](ctx, object, "Forge cluster", inspectForgeClusterFields)
}

func inspectForgeJob(ctx context.Context, object *ObjectDescriptor) (*Inspection, error) {
	return inspectForgePayload[forge_job.Job](ctx, object, "Forge job", inspectForgeJobFields)
}

func inspectForgeTask(ctx context.Context, object *ObjectDescriptor) (*Inspection, error) {
	return inspectForgePayload[forge_task.Task](ctx, object, "Forge task", inspectForgeTaskFields)
}

func inspectForgePass(ctx context.Context, object *ObjectDescriptor) (*Inspection, error) {
	return inspectForgePayload[forge_pass.Pass](ctx, object, "Forge pass", inspectForgePassFields)
}

func inspectForgeExecution(ctx context.Context, object *ObjectDescriptor) (*Inspection, error) {
	return inspectForgePayload[forge_execution.Execution](ctx, object, "Forge execution", inspectForgeExecutionFields)
}

func inspectForgeWorker(ctx context.Context, object *ObjectDescriptor) (*Inspection, error) {
	return inspectForgePayload[forge_worker.Worker](ctx, object, "Forge worker", inspectForgeWorkerFields)
}

func inspectForgeDashboard(ctx context.Context, object *ObjectDescriptor) (*Inspection, error) {
	return inspectForgePayload[forge_dashboard.ForgeDashboard](ctx, object, "Forge dashboard", inspectForgeDashboardFields)
}

// inspectAlarmFields discloses the peer that acknowledged an Alarm. The body
// names no object. Graph edges link the Alarm to the objects its watch reads.
func inspectAlarmFields(alarm *s4wave_alarm.Alarm, addReference func(ReferenceKind, string)) error {
	addReference(ReferenceExternal, alarm.GetAcknowledgedBy())
	return nil
}

func inspectAlarm(ctx context.Context, object *ObjectDescriptor) (*Inspection, error) {
	return inspectForgePayload[s4wave_alarm.Alarm](ctx, object, "Alarm", inspectAlarmFields)
}

// rewriteAlarm carries the Alarm over unchanged.
func rewriteAlarm(ctx context.Context, object *ObjectDescriptor, mapping *IdentityMap) (*RewriteResult, error) {
	return rewriteForgePayload[s4wave_alarm.Alarm](ctx, object, mapping, "Alarm", nil, inspectAlarmFields)
}

// inspectMachineProfileFields discloses cross-Space and Secret references held by a MachineProfile.
func inspectMachineProfileFields(profile *s4wave_backup.MachineProfile, addReference func(ReferenceKind, string)) error {
	for _, rule := range profile.GetFolders() {
		if spaceID := rule.GetCrossSpaceRef().GetSpaceId(); spaceID != "" {
			addReference(ReferenceExternal, spaceID)
		}
	}
	for _, key := range profile.GetSecretObjectKeys() {
		addReference(ReferenceExternal, key)
	}
	return nil
}

func inspectMachineProfile(ctx context.Context, object *ObjectDescriptor) (*Inspection, error) {
	return inspectForgePayload[s4wave_backup.MachineProfile](ctx, object, "MachineProfile", inspectMachineProfileFields)
}

// rewriteMachineProfile carries the MachineProfile over unchanged.
func rewriteMachineProfile(ctx context.Context, object *ObjectDescriptor, mapping *IdentityMap) (*RewriteResult, error) {
	return rewriteForgePayload[s4wave_backup.MachineProfile](ctx, object, mapping, "MachineProfile", nil, inspectMachineProfileFields)
}

// inspectBackupSnapshotFields discloses cross-Space and object references held by a BackupSnapshot.
func inspectBackupSnapshotFields(snapshot *s4wave_backup.BackupSnapshot, addReference func(ReferenceKind, string)) error {
	// Disclose profile, captured UnixFS, delegated Space, and Secret references.
	addReference(ReferenceExternal, snapshot.GetProfileObjectKey())
	for _, cf := range snapshot.GetCapturedFolders() {
		addReference(ReferenceExternal, cf.GetUnixfsObjectKey())
	}
	for _, df := range snapshot.GetDelegatedFolders() {
		if spaceID := df.GetRef().GetSpaceId(); spaceID != "" {
			addReference(ReferenceExternal, spaceID)
		}
	}
	for _, key := range snapshot.GetSecretObjectKeys() {
		addReference(ReferenceExternal, key)
	}
	return nil
}

func inspectBackupSnapshot(ctx context.Context, object *ObjectDescriptor) (*Inspection, error) {
	return inspectForgePayload[s4wave_backup.BackupSnapshot](ctx, object, "BackupSnapshot", inspectBackupSnapshotFields)
}

// rewriteBackupSnapshot carries the BackupSnapshot over unchanged.
func rewriteBackupSnapshot(ctx context.Context, object *ObjectDescriptor, mapping *IdentityMap) (*RewriteResult, error) {
	return rewriteForgePayload[s4wave_backup.BackupSnapshot](ctx, object, mapping, "BackupSnapshot", nil, inspectBackupSnapshotFields)
}

func rewriteForgeCluster(ctx context.Context, object *ObjectDescriptor, mapping *IdentityMap) (*RewriteResult, error) {
	return rewriteForgePayload[forge_cluster.Cluster](ctx, object, mapping, "Forge cluster", nil, inspectForgeClusterFields)
}

func rewriteForgeJob(ctx context.Context, object *ObjectDescriptor, mapping *IdentityMap) (*RewriteResult, error) {
	return rewriteForgePayload[forge_job.Job](ctx, object, mapping, "Forge job", nil, inspectForgeJobFields)
}

func rewriteForgeTask(ctx context.Context, object *ObjectDescriptor, mapping *IdentityMap) (*RewriteResult, error) {
	return rewriteForgePayload[forge_task.Task](ctx, object, mapping, "Forge task", rewriteForgeTaskFields, inspectForgeTaskFields)
}

func rewriteForgePass(ctx context.Context, object *ObjectDescriptor, mapping *IdentityMap) (*RewriteResult, error) {
	return rewriteForgePayload[forge_pass.Pass](ctx, object, mapping, "Forge pass", rewriteForgePassFields, inspectForgePassFields)
}

func rewriteForgeExecution(ctx context.Context, object *ObjectDescriptor, mapping *IdentityMap) (*RewriteResult, error) {
	return rewriteForgePayload[forge_execution.Execution](ctx, object, mapping, "Forge execution", rewriteForgeExecutionFields, inspectForgeExecutionFields)
}

func rewriteForgeWorker(ctx context.Context, object *ObjectDescriptor, mapping *IdentityMap) (*RewriteResult, error) {
	return rewriteForgePayload[forge_worker.Worker](ctx, object, mapping, "Forge worker", nil, inspectForgeWorkerFields)
}

func rewriteForgeDashboard(ctx context.Context, object *ObjectDescriptor, mapping *IdentityMap) (*RewriteResult, error) {
	return rewriteForgePayload[forge_dashboard.ForgeDashboard](ctx, object, mapping, "Forge dashboard", nil, inspectForgeDashboardFields)
}
