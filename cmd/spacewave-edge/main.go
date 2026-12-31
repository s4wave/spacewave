//go:build !js

// Command spacewave-edge runs a minimal Spacewave Device daemon for constrained
// targets. It links only the storage, local provider, Space sync, Flowgraph
// reconciler, and built-in Device capabilities (camera, remote-shell, and
// os/system) without SQL, plugin host, desktop, or CLI command dependencies.
package main

import (
	"context"
	cryptorand "crypto/rand"
	"flag"
	"net/http"
	_ "net/http/pprof" //nolint:gosec // Opt-in profiling listener controlled by --pprof-addr.
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/controller"
	configset_controller "github.com/aperturerobotics/controllerbus/controller/configset/controller"
	"github.com/aperturerobotics/controllerbus/controller/resolver"
	cbc "github.com/aperturerobotics/controllerbus/core"
	"github.com/pkg/errors"
	entrypoint_state "github.com/s4wave/spacewave/bldr/entrypoint/state"
	default_storage "github.com/s4wave/spacewave/bldr/storage/default"
	storage_volume "github.com/s4wave/spacewave/bldr/storage/volume"
	device_flowgraph "github.com/s4wave/spacewave/core/device/flowgraph"
	device_policy "github.com/s4wave/spacewave/core/device/policy"
	device_reclaim "github.com/s4wave/spacewave/core/device/reclaim"
	core_paper "github.com/s4wave/spacewave/core/paper"
	"github.com/s4wave/spacewave/core/provider"
	provider_local "github.com/s4wave/spacewave/core/provider/local"
	"github.com/s4wave/spacewave/core/session"
	session_controller "github.com/s4wave/spacewave/core/session/controller"
	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/core/space"
	space_sobject "github.com/s4wave/spacewave/core/space/sobject"
	track_spacekeys "github.com/s4wave/spacewave/core/space/trackkeys"
	space_world_engine "github.com/s4wave/spacewave/core/space/world/engine"
	terminal_remoteshell "github.com/s4wave/spacewave/core/terminal/remoteshell"
	"github.com/s4wave/spacewave/core/transport"
	block_store_bucket "github.com/s4wave/spacewave/db/block/store/bucket"
	lookup_concurrent "github.com/s4wave/spacewave/db/bucket/lookup/concurrent"
	bucket_setup "github.com/s4wave/spacewave/db/bucket/setup"
	node_controller "github.com/s4wave/spacewave/db/node/controller"
	"github.com/s4wave/spacewave/db/world"
	world_block_engine "github.com/s4wave/spacewave/db/world/block/engine"
	"github.com/s4wave/spacewave/media/camera"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/keypem"
	"github.com/s4wave/spacewave/net/peer"
	os_image "github.com/s4wave/spacewave/os/image"
	os_system_controller "github.com/s4wave/spacewave/os/system/controller"
	s4wave_device_world "github.com/s4wave/spacewave/sdk/device/world"
	flowgraph_nodetype "github.com/s4wave/spacewave/sdk/flowgraph/nodetype"
	"github.com/sirupsen/logrus"
)

// retryMin and retryMax bound exponential backoff for grant redemption and
// Device projection.
const (
	retryMin = 2 * time.Second
	retryMax = time.Minute
)

// edgeConfig holds the CLI options for spacewave-edge.
type edgeConfig struct {
	statePath          string
	deviceGrant        string
	label              string
	allowNodeTypes     []string
	signalingURL       string
	signalingEnvPrefix string
	pprofAddr          string
}

// main parses flags and runs the edge Device daemon until interrupted.
func main() {
	// Bind command-line flags for state, grant, and signaling.
	var cfg edgeConfig
	var allowTypes string
	flag.StringVar(&cfg.statePath, "state-path", ".spacewave-edge", "persistent state directory")
	flag.StringVar(&cfg.deviceGrant, "device-grant", "", "bootstrap grant file path")
	flag.StringVar(&cfg.label, "label", "", "Device label in the Space (defaults to hostname)")

	// Bind capability policy and signaling overrides, then parse flags.
	flag.StringVar(&allowTypes, "allow-node-type", "camera,remote-shell,os/system", "comma-separated Flowgraph node type IDs permitted on this Device")
	flag.StringVar(&cfg.signalingURL, "signaling-url", "https://spacewave.app", "WebRTC signaling server URL")
	flag.StringVar(&cfg.signalingEnvPrefix, "signaling-env-prefix", "spacewave", "WebRTC signaling environment prefix")
	flag.StringVar(&cfg.pprofAddr, "pprof-addr", "", "optional net/http/pprof listen address (for example 127.0.0.1:6060)")
	flag.Parse()

	// Validate required options and resolve defaults.
	le := logrus.NewEntry(logrus.StandardLogger())
	if cfg.deviceGrant == "" {
		le.Fatal("--device-grant is required")
	}
	if cfg.label == "" {
		host, err := os.Hostname()
		if err != nil || host == "" {
			host = "edge-device"
		}
		cfg.label = host
	}
	for part := range strings.SplitSeq(allowTypes, ",") {
		if trimmed := strings.TrimSpace(part); trimmed != "" {
			cfg.allowNodeTypes = append(cfg.allowNodeTypes, trimmed)
		}
	}

	// Start optional pprof listener when explicitly requested.
	if cfg.pprofAddr != "" {
		go func() {
			srv := &http.Server{Addr: cfg.pprofAddr, ReadHeaderTimeout: 10 * time.Second}
			if err := srv.ListenAndServe(); err != nil {
				le.WithError(err).Warn("pprof listener stopped")
			}
		}()
	}

	// Run until SIGINT or SIGTERM arrives.
	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()
	if err := runEdge(ctx, le, cfg); err != nil && ctx.Err() == nil {
		le.WithError(err).Fatal("spacewave-edge failed")
	}
}

// runEdge starts the minimal controller bus, enrolls through the bootstrap
// grant, mounts the Space World, projects this Device, and runs placed nodes.
func runEdge(ctx context.Context, le *logrus.Entry, cfg edgeConfig) error {
	// Ensure the state directory and Device policy file exist before opening storage.
	statePath, err := filepath.Abs(cfg.statePath)
	if err != nil {
		return errors.Wrap(err, "resolve state path")
	}
	if err := os.MkdirAll(statePath, 0o755); err != nil {
		return errors.Wrap(err, "create state directory")
	}
	policyStore, err := loadOrInitPolicy(statePath, cfg.allowNodeTypes)
	if err != nil {
		return err
	}

	// Build the minimal controller bus and register storage factories.
	b, sr, err := cbc.NewCoreBus(ctx, le)
	if err != nil {
		return err
	}
	defer func() {
		if closeErr := b.Close(); closeErr != nil {
			le.WithError(closeErr).Error("close edge bus")
		}
	}()
	sr.AddFactory(node_controller.NewFactory(b))
	sr.AddFactory(lookup_concurrent.NewFactory(b))
	sr.AddFactory(bucket_setup.NewFactory(b))
	sr.AddFactory(storage_volume.NewFactory(b))

	// Register World, Session, Space, and edge Device capability factories.
	sr.AddFactory(block_store_bucket.NewFactory(b))
	sr.AddFactory(world_block_engine.NewFactory(b))
	sr.AddFactory(session_controller.NewFactory(b))
	sr.AddFactory(space_sobject.NewFactory(b))
	sr.AddFactory(space_world_engine.NewFactory(b))
	sessionOpts := []transport.SessionTransportOption{transport.WithChildFactories(
		func(sb bus.Bus) controller.Factory {
			return camera.NewFactory(sb, camera.WithKeyMounter(track_spacekeys.MountSpace))
		},
		func(sb bus.Bus) controller.Factory { return terminal_remoteshell.NewFactory(sb) },
		func(sb bus.Bus) controller.Factory { return core_paper.NewFactory(sb) },
		func(_ bus.Bus) controller.Factory { return os_system_controller.NewFactory(b) },
	)}
	sr.AddFactory(provider_local.NewFactory(b, sessionOpts...))

	// Start configset and built-in Flowgraph node types.
	configSetCtrl, _ := configset_controller.NewController(le, b)
	relConfigSet, err := b.AddController(ctx, configSetCtrl, nil)
	if err != nil {
		return err
	}
	defer relConfigSet()
	relNodeTypes, err := b.AddController(ctx, flowgraph_nodetype.NewController(), nil)
	if err != nil {
		return err
	}
	defer relNodeTypes()

	// Start local s4db storage and register its volume factories.
	storageID := default_storage.StorageID
	storageCtrl := default_storage.NewControllerWithStorage(storageID, default_storage.BuildStorage(b, statePath))
	relStorage, err := b.AddController(ctx, storageCtrl, nil)
	if err != nil {
		return err
	}
	defer relStorage()
	if !storageCtrl.RegisterFactories(b, sr) {
		return errors.New("no available storage methods")
	}

	// Open the daemon volume and node controller.
	volCtrl, volRef, err := storage_volume.ExecVolumeController(ctx, b, entrypoint_state.NewVolumeConfig(storageID))
	if err != nil {
		return err
	}
	defer volRef.Release()
	vol, err := volCtrl.GetVolume(ctx)
	if err != nil {
		return err
	}
	_, _, nodeRef, err := bus.ExecOneOff(ctx, b, resolver.NewLoadControllerWithConfig(&node_controller.Config{}), nil, nil)
	if err != nil {
		return err
	}
	defer nodeRef.Release()

	// Start the session, Space shared-object, and local provider controllers.
	_, sessCtrlRef, err := b.AddDirective(ctx, resolver.NewLoadControllerWithConfig(&session_controller.Config{
		VolumeId: vol.GetID(),
	}), nil)
	if err != nil {
		return err
	}
	defer sessCtrlRef.Release()
	_, spaceSoRef, err := b.AddDirective(ctx, resolver.NewLoadControllerWithConfig(&space_sobject.Config{}), nil)
	if err != nil {
		return err
	}
	defer spaceSoRef.Release()

	// Start the local provider with WebRTC signaling.
	_, provCtrlRef, err := b.AddDirective(ctx, resolver.NewLoadControllerWithConfig(&provider_local.Config{
		ProviderId:         provider_local.ProviderID,
		StorageId:          storageID,
		SignalingUrl:       cfg.signalingURL,
		SignalingEnvPrefix: cfg.signalingEnvPrefix,
	}), nil)
	if err != nil {
		return err
	}
	defer provCtrlRef.Release()

	// Load or create the persistent Device key and read the bootstrap grant.
	privKey, peerID, pemData, err := loadOrCreateIdentity(filepath.Join(statePath, "device-identity.pem"))
	if err != nil {
		return err
	}
	grant, err := os_image.ReadGrant(cfg.deviceGrant)
	if err != nil {
		return errors.Wrap(err, "read device grant")
	}
	le.WithFields(logrus.Fields{
		"peer":  peerID.String(),
		"space": grant.GetSharedObjectId(),
		"label": cfg.label,
	}).Info("spacewave-edge starting")

	// Enroll through the grant (or restore the existing session) and retain it.
	localAcc, releaseEnrollment, err := enrollAndMountSession(ctx, le, b, privKey, peerID, pemData, grant)
	if err != nil {
		return err
	}
	defer releaseEnrollment()

	// Look up the Space reference and mount its body.
	spaceID := grant.GetSharedObjectId()
	soRef, err := lookupSpaceRef(localAcc, spaceID)
	if err != nil {
		return err
	}
	mounted, mountedRef, err := space.ExMountSpaceSoBody(ctx, b, soRef, false, nil)
	if err != nil {
		return errors.Wrap(err, "mount Space body")
	}
	defer mountedRef.Release()

	// Extract the Space World engine and its bus identifier.
	body := mounted.GetSharedObjectBody()
	engine := body.GetWorldEngine()
	engineID := body.GetWorldEngineID()

	// Project the Device object into the Space World in the background so
	// reconciliation starts immediately once the World is readable.
	deviceKey := s4wave_device_world.EnrolledDeviceObjectKey(peerID)
	projectCtx, projectCancel := context.WithCancel(ctx)
	defer projectCancel()
	go projectDeviceLoop(projectCtx, le, engine, peerID, cfg.label)

	// Reconcile Flowgraph nodes placed on this Device until shutdown.
	le.WithFields(logrus.Fields{
		"device":    deviceKey,
		"engine_id": engineID,
		"allowed":   strings.Join(policyStore.Snapshot().GetNodeTypeId(), ","),
	}).Info("spacewave-edge reconciling placed Flowgraph nodes")
	forgeWorker := device_flowgraph.NewForgeWorkerWatch()
	forgeWorker.FollowHold(ctx, le, device_reclaim.DefaultHoldPath())
	reconciler := device_flowgraph.NewReconciler(
		le,
		b,
		engine,
		engineID,
		spaceID,
		policyStore,
		forgeWorker,
		deviceKey,
		peerID.String(),
		func() func() { return func() {} },
	)
	return reconciler.Run(ctx)
}

// loadOrInitPolicy ensures the state directory's device policy allows the
// configured node types and returns a PolicyStore backed by it.
func loadOrInitPolicy(statePath string, allowTypes []string) (*device_policy.PolicyStore, error) {
	// Read any existing policy file, defaulting to an empty policy.
	policy, err := device_policy.ReadFile(statePath)
	if err != nil {
		return nil, errors.Wrap(err, "read device policy")
	}

	// Merge requested node types into the allow list and persist if changed.
	allowed := make(map[string]struct{}, len(policy.NodeTypeId))
	for _, typeID := range policy.NodeTypeId {
		allowed[typeID] = struct{}{}
	}
	changed := false
	for _, typeID := range allowTypes {
		if _, ok := allowed[typeID]; !ok {
			allowed[typeID] = struct{}{}
			policy.NodeTypeId = append(policy.NodeTypeId, typeID)
			changed = true
		}
	}
	if changed {
		policy.Revision++
		if err := device_policy.WriteFile(statePath, policy); err != nil {
			return nil, errors.Wrap(err, "write device policy")
		}
	}
	return device_policy.NewPolicyStore(statePath)
}

// loadOrCreateIdentity loads the Ed25519 Device key from path or generates one.
func loadOrCreateIdentity(path string) (crypto.PrivKey, peer.ID, []byte, error) {
	// Reuse the existing key when present.
	if pemData, err := os.ReadFile(path); err == nil {
		priv, err := keypem.ParseIdentityPrivKeyPem(pemData)
		if err != nil {
			return nil, "", nil, errors.Wrap(err, "parse device identity")
		}
		if priv == nil {
			return nil, "", nil, errors.New("device identity private key is empty")
		}
		pid, err := peer.IDFromPrivateKey(priv)
		if err != nil {
			return nil, "", nil, errors.Wrap(err, "derive device peer id")
		}
		return priv, pid, pemData, nil
	} else if !os.IsNotExist(err) {
		return nil, "", nil, errors.Wrap(err, "read device identity")
	}

	// Generate and persist a new Ed25519 key.
	priv, _, err := crypto.GenerateEd25519Key(cryptorand.Reader)
	if err != nil {
		return nil, "", nil, errors.Wrap(err, "generate device identity")
	}
	pemData, err := keypem.MarshalPrivKeyPem(priv)
	if err != nil {
		return nil, "", nil, errors.Wrap(err, "marshal device identity")
	}
	if err := os.WriteFile(path, pemData, 0o600); err != nil {
		return nil, "", nil, errors.Wrap(err, "write device identity")
	}
	pid, err := peer.IDFromPrivateKey(priv)
	if err != nil {
		return nil, "", nil, errors.Wrap(err, "derive device peer id")
	}
	return priv, pid, pemData, nil
}

// enrollAndMountSession creates or reuses the local account for peerID,
// redeems the bootstrap grant with backoff until admitted, starts P2P sync,
// retains the Space owner peer, and mounts the Session.
func enrollAndMountSession(
	ctx context.Context,
	le *logrus.Entry,
	b bus.Bus,
	privKey crypto.PrivKey,
	peerID peer.ID,
	pemData []byte,
	grant *sobject.SOInviteMessage,
) (*provider_local.ProviderAccount, func(), error) {
	// Look up the local provider and session controller on the bus.
	provIface, provRef, err := provider.ExLookupProvider(ctx, b, provider_local.ProviderID, false, nil)
	if err != nil {
		return nil, nil, errors.Wrap(err, "lookup local provider")
	}
	localProv, ok := provIface.(*provider_local.Provider)
	if !ok {
		provRef.Release()
		return nil, nil, errors.New("unexpected local provider type")
	}
	sessionCtrl, sessCtrlRef, err := session.ExLookupSessionController(ctx, b, "", false, nil)
	if err != nil {
		provRef.Release()
		return nil, nil, errors.Wrap(err, "lookup session controller")
	}

	// Reuse the existing session for peerID, or create and register a new one.
	entry, err := findLocalSessionByPeerID(ctx, sessionCtrl, localProv, peerID.String())
	if err != nil {
		sessCtrlRef.Release()
		provRef.Release()
		return nil, nil, err
	}
	if entry == nil {
		sessRef, err := localProv.CreateLocalAccountAndSessionWithKey(ctx, "", pemData)
		if err != nil {
			sessCtrlRef.Release()
			provRef.Release()
			return nil, nil, errors.Wrap(err, "create local session")
		}
		meta := &session.SessionMetadata{
			ProviderDisplayName: "Local",
			ProviderId:          sessRef.GetProviderResourceRef().GetProviderId(),
			ProviderAccountId:   sessRef.GetProviderResourceRef().GetProviderAccountId(),
			CreatedAt:           time.Now().UnixMilli(),
		}
		entry, err = sessionCtrl.RegisterSession(ctx, sessRef, meta)
		if err != nil {
			sessCtrlRef.Release()
			provRef.Release()
			return nil, nil, errors.Wrap(err, "register local session")
		}
	}
	sessCtrlRef.Release()

	// Access the local account and redeem the grant until admitted.
	sessRef := entry.GetSessionRef()
	accountID := sessRef.GetProviderResourceRef().GetProviderAccountId()
	accIface, accRel, err := localProv.AccessProviderAccount(ctx, accountID, nil)
	if err != nil {
		provRef.Release()
		return nil, nil, errors.Wrap(err, "access local provider account")
	}
	localAcc, ok := accIface.(*provider_local.ProviderAccount)
	if !ok {
		accRel()
		provRef.Release()
		return nil, nil, errors.New("unexpected local provider account type")
	}
	for wait := retryMin; ; wait = min(2*wait, retryMax) {
		redeemed, err := accountRedeemedInvite(ctx, localAcc, grant)
		if err == nil && redeemed {
			if err := localAcc.EnsureConfiguredSessionTransport(ctx, privKey); err != nil {
				accRel()
				provRef.Release()
				return nil, nil, errors.Wrap(err, "start session transport")
			}
			if !localAcc.IsP2PSyncRunning() {
				if err := localAcc.StartPersistentP2PSync(ctx, localAcc.GetSessionTransport()); err != nil {
					accRel()
					provRef.Release()
					return nil, nil, errors.Wrap(err, "start P2P sync")
				}
			}
			break
		}
		if err == nil {
			joined, joinErr := localAcc.JoinViaInvite(ctx, privKey, grant, "")
			if joinErr == nil && !joined.Pending {
				break
			}
			if joinErr == nil && joined.Pending {
				le.Info("Device enrollment waiting for Space owner approval")
			} else {
				le.WithError(joinErr).Warn("Device grant redemption failed, retrying")
			}
		} else {
			le.WithError(err).Warn("check invite redemption failed, retrying")
		}
		select {
		case <-ctx.Done():
			accRel()
			provRef.Release()
			return nil, nil, ctx.Err()
		//gostyle:timer backoff
		case <-time.After(wait):
		}
	}

	// Retain the Space owner link and mount the Session for the daemon lifetime.
	ownerPeerID, err := peer.IDB58Decode(grant.GetOwnerPeerId())
	if err != nil {
		accRel()
		provRef.Release()
		return nil, nil, errors.Wrap(err, "parse grant owner peer id")
	}
	if err := localAcc.RetainP2PPeer(ctx, ownerPeerID); err != nil {
		accRel()
		provRef.Release()
		return nil, nil, errors.Wrap(err, "retain grant owner link")
	}
	_, mountedSessRef, err := session.ExMountSession(ctx, b, sessRef, false, nil)
	if err != nil {
		accRel()
		provRef.Release()
		return nil, nil, errors.Wrap(err, "mount Device session")
	}
	release := func() {
		mountedSessRef.Release()
		accRel()
		provRef.Release()
	}
	return localAcc, release, nil
}

// findLocalSessionByPeerID returns the registered local Session entry for peerID,
// or nil when no registered local Session holds that identity.
func findLocalSessionByPeerID(
	ctx context.Context,
	sessionCtrl session.SessionController,
	localProv *provider_local.Provider,
	peerID string,
) (*session.SessionListEntry, error) {
	// Inspect each registered local session for a matching peer ID.
	entries, err := sessionCtrl.ListSessions(ctx)
	if err != nil {
		return nil, errors.Wrap(err, "list sessions")
	}
	for _, entry := range entries {
		ref := entry.GetSessionRef()
		provRef := ref.GetProviderResourceRef()
		if provRef.GetProviderId() != provider_local.ProviderID {
			continue
		}
		accIface, accRel, err := localProv.AccessProviderAccount(ctx, provRef.GetProviderAccountId(), nil)
		if err != nil {
			return nil, errors.Wrap(err, "access local account")
		}
		localAcc, ok := accIface.(*provider_local.ProviderAccount)
		if !ok {
			accRel()
			continue
		}
		sess, sessRel, err := localAcc.MountSession(ctx, ref, nil)
		if err != nil {
			accRel()
			return nil, errors.Wrap(err, "mount local session")
		}
		match := sess.GetPeerId().String() == peerID
		sessRel()
		accRel()
		if match {
			return entry, nil
		}
	}
	return nil, nil
}

// accountRedeemedInvite reports whether localAcc already holds grant's Space
// with grant's invite ID recorded.
func accountRedeemedInvite(ctx context.Context, localAcc *provider_local.ProviderAccount, grant *sobject.SOInviteMessage) (bool, error) {
	// Look up the grant's shared object in the account's list.
	entries := localAcc.GetSharedObjectList().GetSharedObjects()
	idx := slices.IndexFunc(entries, func(entry *sobject.SharedObjectListEntry) bool {
		return entry.GetRef().GetProviderResourceRef().GetId() == grant.GetSharedObjectId()
	})
	if idx == -1 {
		return false, nil
	}

	// Read the shared object's host state and check for the invite ID.
	so, release, err := localAcc.MountSharedObject(ctx, entries[idx].GetRef(), nil)
	if err != nil {
		return false, errors.Wrap(err, "mount shared object")
	}
	defer release()
	localSO, ok := so.(*provider_local.SharedObject)
	if !ok {
		return false, errors.New("unexpected shared object type")
	}
	state, err := localSO.GetSOHostState(ctx)
	if err != nil {
		return false, errors.Wrap(err, "read shared object state")
	}
	return sobject.FindInvite(state, grant.GetInviteId()) != nil, nil
}

// lookupSpaceRef returns the SharedObjectRef for spaceID from localAcc.
func lookupSpaceRef(localAcc *provider_local.ProviderAccount, spaceID string) (*sobject.SharedObjectRef, error) {
	for _, entry := range localAcc.GetSharedObjectList().GetSharedObjects() {
		if entry.GetRef().GetProviderResourceRef().GetId() == spaceID {
			return entry.GetRef(), nil
		}
	}
	return nil, errors.Errorf("Space %q not found in local account", spaceID)
}

// projectDeviceLoop ensures this Device's object exists in the Space World,
// retrying with backoff while the World finishes syncing.
func projectDeviceLoop(ctx context.Context, le *logrus.Entry, engine world.Engine, peerID peer.ID, label string) {
	ws := world.NewEngineWorldState(engine, true)
	for wait := retryMin; ; wait = min(2*wait, retryMax) {
		key, _, err := s4wave_device_world.EnsureDevice(ctx, ws, peerID, label)
		if err == nil {
			le.WithFields(logrus.Fields{
				"device": key,
				"label":  label,
			}).Info("Device object projected into Space World")
			return
		}
		if ctx.Err() != nil {
			return
		}
		le.WithError(err).Warn("Device object projection waiting for Space World")
		select {
		case <-ctx.Done():
			return
		//gostyle:timer backoff
		case <-time.After(wait):
		}
	}
}
