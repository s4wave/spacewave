//go:build !js

package bldr_project_controller

import (
	"context"
	"slices"
	"sync"
	"sync/atomic"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/controller"
	"github.com/aperturerobotics/controllerbus/directive"
	"github.com/aperturerobotics/util/keyed"
	"github.com/aperturerobotics/util/routine"
	"github.com/pkg/errors"
	bldr_manifest "github.com/s4wave/spacewave/bldr/manifest"
	bldr_project "github.com/s4wave/spacewave/bldr/project"
	web_pkg "github.com/s4wave/spacewave/bldr/web/pkg"
	"github.com/s4wave/spacewave/db/world"
	"github.com/sirupsen/logrus"
)

// Version is the version of the controller implementation.
var Version = controller.MustParseVersion("0.0.1")

// ControllerID is the ID of the controller.
const ControllerID = ConfigID

// Controller is the bldr Project controller.
type Controller struct {
	// le is the root logger.
	le *logrus.Entry
	// bus is the controller bus.
	bus bus.Bus

	// manifestBuilders retains builds by their base58-encoded configuration.
	manifestBuilders *keyed.KeyedRefCount[string, *manifestBuilderTracker]
	// remotes is the set of keyed remote access controllers.
	remotes *keyed.KeyedRefCount[string, *remoteTracker]
	// frontend owns the retained graph for watched browser development.
	frontend *FrontendService
	// startup manages the set of "start" plugins listed in the config.
	startup *routine.StateRoutineContainer[*bldr_project.StartConfig]

	// publisher holds the status sinks and build target metadata.
	publisher statusPublisher

	// mtx serializes project config changes and builder registration.
	mtx sync.Mutex
	// conf is the current controller config.
	conf atomic.Pointer[Config]
	// routines owns the post-Execute tracker and startup lifetimes.
	routines web_pkg.RoutineGroup
	// lifecycleMtx guards close state and closeDone.
	lifecycleMtx sync.Mutex
	// closed rejects work after shutdown begins.
	closed bool
	// closeDone closes after all owned routines have stopped.
	closeDone chan struct{}
}

// errControllerClosed is returned when the controller is already closed.
var errControllerClosed = errors.New("bldr project controller is closed")

// NewController constructs a new controller.
func NewController(le *logrus.Entry, bus bus.Bus, cc *Config) *Controller {
	// Registries are initialized here and started by Execute.
	ctrl := &Controller{
		le:  le,
		bus: bus,
	}
	ctrl.conf.Store(cc)
	if cc.GetFrontendDevelopment() {
		ctrl.frontend = newFrontendService(le, bus)
	}
	buildBackoff := cc.GetBuildBackoff()
	ctrl.manifestBuilders = keyed.NewKeyedRefCountWithLogger(
		func(key string) (keyed.Routine, *manifestBuilderTracker) {
			r, tracker := ctrl.newManifestBuilderRoutine(key)
			return ctrl.routines.Wrap(r), tracker
		},
		le,
		keyed.WithRetry[string, *manifestBuilderTracker](buildBackoff),
	)
	ctrl.remotes = keyed.NewKeyedRefCountWithLogger(
		func(key string) (keyed.Routine, *remoteTracker) {
			r, tracker := ctrl.newRemoteTracker(key)
			return ctrl.routines.Wrap(r), tracker
		},
		le,
		keyed.WithRetry[string, *remoteTracker](buildBackoff),
	)

	// Startup tasks share the controller's shutdown group with build routines.
	ctrl.startup = routine.NewStateRoutineContainerWithLoggerVT[*bldr_project.StartConfig](le, routine.WithRetry(buildBackoff))
	ctrl.startup.SetStateRoutine(func(ctx context.Context, conf *bldr_project.StartConfig) error {
		if !ctrl.routines.Begin() {
			return context.Canceled
		}
		defer ctrl.routines.Done()
		return ctrl.executeStartup(ctx, conf)
	})
	return ctrl
}

// GetConfig returns the current config.
func (c *Controller) GetConfig() *Config {
	return c.conf.Load()
}

// SetManifestBuilderStatusSink sets the manifest builder status sink.
func (c *Controller) SetManifestBuilderStatusSink(sink ManifestBuilderStatusSink) {
	// Replace the observer before publishing the current build states.
	c.publisher.setManifestBuilderSink(sink)

	// Call observers outside the sink lock so they can replace themselves.
	for _, builder := range c.getRunningManifestBuilders() {
		builder.tracker.publishManifestBuilderStatus()
	}
}

// SetProjectConfigStatusSink sets the project config status sink.
func (c *Controller) SetProjectConfigStatusSink(sink ProjectConfigStatusSink) {
	// Publish the current configuration after installing the observer.
	c.publisher.setProjectConfigSink(sink)
	c.publisher.publishProjectConfigStatus(c.conf.Load().GetProjectConfig())
}

// GetControllerInfo returns information about the controller.
func (c *Controller) GetControllerInfo() *controller.Info {
	return controller.NewInfo(
		ControllerID,
		Version,
		"bldr project controller",
	)
}

// UpdateProjectConfig applies an updated project config restarting affected manifest builders.
func (c *Controller) UpdateProjectConfig(nextConf *bldr_project.ProjectConfig) error {
	// Reject invalid replacements before changing any running build.
	if err := nextConf.Validate(); err != nil {
		return err
	}

	// Configuration updates and shutdown use lifecycleMtx before mtx.
	c.lifecycleMtx.Lock()
	if c.closed {
		c.lifecycleMtx.Unlock()
		return errControllerClosed
	}
	defer c.lifecycleMtx.Unlock()

	// Take the controller mutex for the reconciliation.
	c.mtx.Lock()
	defer c.mtx.Unlock()

	// Reconcile startup plugins with the replacement configuration.
	c.startup.SetState(nextConf.GetStart())

	// Skip the update when the configuration is unchanged.
	prevCtrlConf := c.conf.Load()
	prevConf := prevCtrlConf.GetProjectConfig()
	if nextConf.EqualVT(prevConf) {
		return nil
	}

	// Store a detached configuration before reconciling its builders.
	nextCtrlConf := prevCtrlConf.CloneVT()
	nextCtrlConf.ProjectConfig = nextConf.CloneVT()
	if c.frontend != nil {
		if err := c.frontend.configure(nextCtrlConf); err != nil {
			return err
		}
	}
	c.conf.Store(nextCtrlConf)
	c.publisher.publishProjectConfigStatus(nextConf)

	// Reconcile each running builder with the replacement configuration.
	nextManifests := nextConf.GetManifests()
	nextRemotes := nextConf.GetRemotes()
	nextDeps := resolveWebPkgDeps(c.le, nextManifests)
	for _, builder := range c.getRunningManifestBuilders() {
		nextManifest, manifestExists := nextManifests[builder.conf.GetManifestId()]
		remoteConf := nextRemotes[builder.conf.GetRemoteId()]
		switch classifyManifestBuilderUpdate(manifestExists, remoteConf) {
		case manifestBuilderManifestRemoved:
			builder.tracker.failWithError(bldr_project.ErrManifestConfNotFound)
			c.manifestBuilders.RemoveKey(builder.key)
		case manifestBuilderRemoteRemoved:
			builder.tracker.failWithError(bldr_project.ErrRemoteNotFound)
			c.manifestBuilders.RemoveKey(builder.key)
		case manifestBuilderRetained:
			// Restart a build whose manifest, dependencies or remote changed
			// or never resolved, so it reads the replacement inputs.
			c.manifestBuilders.RestartRoutine(
				builder.key,
				func(_ string, trk *manifestBuilderTracker) bool {
					currDeps, currRemoteConf := trk.deps.Load(), trk.remoteConf.Load()
					return currDeps == nil ||
						!slices.Equal(*currDeps, nextDeps[builder.conf.GetManifestId()]) ||
						!trk.manifestConf.Load().EqualVT(nextManifest) ||
						currRemoteConf == nil ||
						!remoteConf.EqualVT(currRemoteConf)
				},
			)
		}
	}

	return nil
}

// manifestBuilderUpdate is what a project config update does to one running
// manifest builder.
type manifestBuilderUpdate int

const (
	// manifestBuilderRetained keeps the builder, restarting it when its
	// inputs changed.
	manifestBuilderRetained manifestBuilderUpdate = iota
	// manifestBuilderManifestRemoved fails and removes a builder whose
	// manifest no longer exists.
	manifestBuilderManifestRemoved
	// manifestBuilderRemoteRemoved fails and removes a builder whose remote
	// no longer exists.
	manifestBuilderRemoteRemoved
)

// classifyManifestBuilderUpdate classifies a running builder by whether its
// manifest still exists and its remote's replacement config.
func classifyManifestBuilderUpdate(manifestExists bool, remoteConf *bldr_project.RemoteConfig) manifestBuilderUpdate {
	switch {
	case !manifestExists:
		return manifestBuilderManifestRemoved
	case remoteConf == nil:
		return manifestBuilderRemoteRemoved
	default:
		return manifestBuilderRetained
	}
}

// BuildManifestBuilderConfigs compiles a set of manifests linking them to the remote object key.
//
// Returns the list of created manifest refs and corresponding object keys.
func (c *Controller) BuildManifestBuilderConfigs(
	ctx context.Context,
	manifestBuilderConfigs []*ManifestBuilderConfig,
) ([]*bldr_manifest.ManifestRef, []string, error) {
	manifestRefs, manifestObjKeys, release, err := c.BuildAndRetainManifestBuilderConfigs(ctx, manifestBuilderConfigs)
	if release != nil {
		defer release()
	}
	return manifestRefs, manifestObjKeys, err
}

// BuildAndRetainManifestBuilderConfigs compiles a set of manifests and keeps
// their builder references alive until the returned release callback runs, so
// downstream FetchManifest callers can reuse the validated watching builders
// without re-validating or losing file watches in between.
func (c *Controller) BuildAndRetainManifestBuilderConfigs(
	ctx context.Context,
	manifestBuilderConfigs []*ManifestBuilderConfig,
) ([]*bldr_manifest.ManifestRef, []string, func(), error) {
	// Register the complete build before a compiler can fetch a dependency.
	refs, err := c.addManifestBuilderRefs(manifestBuilderConfigs, false)
	if err != nil {
		return nil, nil, nil, err
	}
	manifestRefs, manifestObjKeys, err := awaitManifestBuilderRefs(ctx, refs)
	if err != nil {
		releaseManifestBuilderRefs(refs)
		return manifestRefs, manifestObjKeys, nil, err
	}

	// Return an idempotent release callback for the retained builder references.
	var releaseOnce sync.Once
	release := func() {
		releaseOnce.Do(func() {
			releaseManifestBuilderRefs(refs)
		})
	}
	return manifestRefs, manifestObjKeys, release, nil
}

// awaitManifestBuilderRefs awaits each retained build and returns the
// manifest refs and object keys, keeping completed results on failure.
func awaitManifestBuilderRefs(
	ctx context.Context,
	refs []*ManifestBuilderRef,
) ([]*bldr_manifest.ManifestRef, []string, error) {
	var manifestObjKeys []string
	var manifestRefs []*bldr_manifest.ManifestRef
	for _, ref := range refs {
		result, err := ref.GetResultPromiseContainer().Await(ctx)
		if err != nil {
			return manifestRefs, manifestObjKeys, err
		}

		manifestObjKeys = append(manifestObjKeys, bldr_manifest.NewManifestArtifactKey(result.GetBuilderResult().GetManifestRef().GetManifestRef()))
		manifestRefs = append(manifestRefs, result.GetBuilderResult().GetManifestRef())
	}

	return manifestRefs, manifestObjKeys, nil
}

// releaseManifestBuilderRefs releases each retained build.
func releaseManifestBuilderRefs(refs []*ManifestBuilderRef) {
	for _, ref := range refs {
		ref.Release()
	}
}

// AddManifestBuilderRef adds a reference to a manifest compiler.
func (c *Controller) AddManifestBuilderRef(conf *ManifestBuilderConfig) (*ManifestBuilderRef, error) {
	refs, err := c.addManifestBuilderRefs([]*ManifestBuilderConfig{conf}, false)
	if err != nil {
		return nil, err
	}
	return refs[0], nil
}

// AddRemoteRef adds a reference to a Remote.
// Returns ErrRemoteNotFound if the remote was not found.
func (c *Controller) AddRemoteRef(remoteID string) (*RemoteRef, error) {
	// Retention and shutdown share the lifecycle-before-registry lock order.
	c.lifecycleMtx.Lock()
	defer c.lifecycleMtx.Unlock()

	// Reject references after the controller closes.
	if c.closed {
		return nil, errControllerClosed
	}

	// Take the controller mutex for the remote registry.
	c.mtx.Lock()
	defer c.mtx.Unlock()

	// Keep only remotes declared by the current project configuration.
	projConf := c.conf.Load().GetProjectConfig()
	_, ok := projConf.GetRemotes()[remoteID]
	if !ok {
		return nil, bldr_project.ErrRemoteNotFound
	}

	// Add a reference to the remote tracker.
	ref, tracker, _ := c.remotes.AddKeyRef(remoteID)
	return newRemoteRef(ref, tracker), nil
}

// WaitRemote adds a reference to a remote and waits for it to be ready.
func (c *Controller) WaitRemote(ctx context.Context, remoteID string) (world.Engine, *RemoteRef, error) {
	// Retain the remote while its world engine becomes available.
	remoteRef, err := c.AddRemoteRef(remoteID)
	if err != nil {
		return nil, nil, err
	}

	// Await the remote world engine and return it with the reference.
	remoteEngPtr, err := remoteRef.GetResultPromise().Await(ctx)
	if err != nil {
		remoteRef.Release()
		return nil, nil, err
	}
	remoteEng := *remoteEngPtr
	return remoteEng, remoteRef, nil
}

// AddFetchManifestBuilderRef retains an active dependency build or starts its
// default configuration when none exists. The caller releases both references.
func (c *Controller) AddFetchManifestBuilderRef(ctx context.Context, manifestMeta *bldr_manifest.ManifestMeta) (*ManifestBuilderRef, *RemoteRef, error) {
	// All dependency builds use the project's configured fetch remote.
	manifestRemoteID := c.conf.Load().GetFetchManifestRemote()
	if manifestRemoteID == "" {
		return nil, nil, errors.Wrap(bldr_project.ErrEmptyRemoteID, "fetch_manifest: in project controller config")
	}

	// Wait for the manifest remote's world engine.
	_, remoteRef, err := c.WaitRemote(ctx, manifestRemoteID)
	if err != nil {
		return nil, nil, err
	}

	// Read the remote's base object key and require it to be set.
	baseObjKey := remoteRef.GetRemoteConfig().GetObjectKey()
	if baseObjKey == "" {
		remoteRef.Release()
		return nil, nil, errors.Wrap(world.ErrEmptyObjectKey, "fetch_manifest: remote")
	}

	// An unspecified build type retains the development-build default.
	buildType := manifestMeta.GetBuildType()
	if buildType == "" {
		buildType = string(bldr_manifest.BuildType_DEV)
		manifestMeta.BuildType = buildType
	}

	// Reuse the configured build selected by the enclosing target.
	manifestBuilderRef, err := c.addFetchManifestBuildRef(NewManifestBuilderConfig(
		manifestMeta.GetManifestId(),
		buildType,
		manifestMeta.GetPlatformId(),
		manifestRemoteID,
	))
	if err != nil {
		remoteRef.Release()
		return nil, nil, err
	}
	return manifestBuilderRef, remoteRef, nil
}

// Execute executes the controller goroutine.
func (c *Controller) Execute(ctx context.Context) error {
	// Start owned registries only while the controller still accepts work.
	c.lifecycleMtx.Lock()
	if c.closed {
		c.lifecycleMtx.Unlock()
		return context.Canceled
	}

	// Reconfigure and run the frontend with the current configuration.
	if c.frontend != nil {
		if err := c.frontend.start(ctx, c.GetConfig()); err != nil {
			c.lifecycleMtx.Unlock()
			return err
		}
	}

	// Keyed routines retain ctx after Execute returns.
	c.manifestBuilders.SetContext(ctx, true)
	c.remotes.SetContext(ctx, true)
	start := c.GetConfig().GetStart()
	c.lifecycleMtx.Unlock()

	// Start the startup plugin loader when requested.
	if start {
		c.StartStartup(ctx)
	}

	return nil
}

// StartStartup loads the plugins in the project start config while ctx is active.
func (c *Controller) StartStartup(ctx context.Context) {
	// Startup belongs to the same lifetime as the build and remote registries.
	c.lifecycleMtx.Lock()
	defer c.lifecycleMtx.Unlock()
	if c.closed {
		return
	}
	c.startup.SetContext(ctx, true)
	c.startup.SetState(c.GetConfig().GetProjectConfig().GetStart())
}

// HandleDirective asks if the handler can resolve the directive.
// If the handler can resolve the directive, HandleDirective returns a resolver.
// Otherwise, HandleDirective returns nil.
// Any unexpected errors are returned for logging.
// It is safe to add a reference to the directive during this call.
func (c *Controller) HandleDirective(
	ctx context.Context,
	di directive.Instance,
) ([]directive.Resolver, error) {
	// Closed controllers cannot contribute new dependency resolvers.
	c.lifecycleMtx.Lock()
	closed := c.closed
	c.lifecycleMtx.Unlock()
	if closed {
		return nil, nil
	}

	// Project manifests are available through the ordinary fetch directive.
	dir := di.GetDirective()
	switch d := dir.(type) {
	case bldr_manifest.FetchManifest:
		return directive.R(c.resolveFetchManifest(di, d), nil)
	}

	return nil, nil
}

// Close cancels owned work and joins its routines before returning.
func (c *Controller) Close() error {
	// Concurrent callers join the same shutdown operation.
	c.lifecycleMtx.Lock()
	if c.closed {
		done := c.closeDone
		c.lifecycleMtx.Unlock()
		<-done
		return nil
	}
	c.closed = true
	c.closeDone = make(chan struct{})
	done := c.closeDone
	c.routines.StopAccepting()
	c.lifecycleMtx.Unlock()

	// Cancel the registries before waiting for all accepted work to finish.
	c.manifestBuilders.ClearContext()
	c.remotes.ClearContext()
	c.startup.ClearContext()
	if c.frontend != nil {
		c.frontend.Close()
	}
	c.routines.Wait()

	// No routine is left to resolve what the callers still wait for. A finished
	// build keeps its result.
	for _, builder := range c.manifestBuilders.GetKeysWithData() {
		results := builder.Data.resultPromiseCtr
		if finished, _ := results.GetPromise(); finished == nil {
			results.SetResult(nil, errControllerClosed)
		}
	}
	for _, remote := range c.remotes.GetKeysWithData() {
		remote.Data.resultPromise.SetResult(nil, errControllerClosed)
	}
	close(done)
	return nil
}

// _ verifies the controller interface.
var _ controller.Controller = (*Controller)(nil)
