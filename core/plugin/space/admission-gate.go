package plugin_space

import (
	"context"
	"slices"
	"sync"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/directive"
	manifest "github.com/s4wave/spacewave/bldr/manifest"
	bldr_plugin "github.com/s4wave/spacewave/bldr/plugin"
)

// admissionGate tells the watch loop which plugin builds from the Space World
// may run on this device. Any member of the Space can add a plugin, so a build
// may run only if it belongs to the signed release or the development build, or
// if the user of this device approved it. A build is identified by its manifest
// root.
//
// The gate asks with one AdmitPluginRoot directive per root, for the session
// peer. A value means the build may run. The root is refused when the directive
// goes idle without a value, and also when the gate has no peer. Until the
// directive first answers, the root is pending, and the watch loop leaves the
// plugin's current load alone.
//
// The host scheduler makes the same check before it starts a build, so the gate
// is not the security boundary. The Space needs the answers itself because the
// scheduler can only wait for an approval. The Space can instead load the
// release's build, unload a pinned plugin, or stop a build whose approval was
// withdrawn.
//
// Only the watch loop goroutine uses the gate. The directive callbacks run on
// other goroutines, so they only set the flags of a watch, under its lock, and
// wake the loop.
type admissionGate struct {
	// b is the bus the admission directives are added on.
	b bus.Bus
	// peerID is the session peer the device's approvals are keyed by.
	peerID string
	// wake wakes the watch loop when an admission changes.
	wake func()
	// watches is the watch of each plugin's root, by plugin ID and root.
	watches map[sourceRoot]*admissionWatch
}

// admissionWatch holds one AdmitPluginRoot directive.
type admissionWatch struct {
	// mtx guards admitted and decided.
	mtx sync.Mutex
	// admitted is set while the directive has a value.
	admitted bool
	// decided is set once the directive went idle or had a value.
	decided bool
	// used is set when the current pass checked the root.
	used bool
	// release releases the directive and its callback.
	release func()
}

// newAdmissionGate constructs an admissionGate.
func newAdmissionGate(b bus.Bus, peerID string, wake func()) *admissionGate {
	return &admissionGate{b: b, peerID: peerID, wake: wake, watches: make(map[sourceRoot]*admissionWatch)}
}

// admitted checks the builds in refs for pluginID and returns two lists in the
// same order. The admitted list contains the builds that may run. The open list
// also contains the builds that are still pending, so it is longer than
// admitted while any answer is missing. The first call for a root starts
// watching it.
func (g *admissionGate) admitted(ctx context.Context, pluginID string, refs []*manifest.ManifestRef) (admitted, open []*manifest.ManifestRef) {
	for _, ref := range refs {
		w := g.watch(ctx, sourceRoot{pluginID: pluginID, root: manifestRoot(ref)})
		w.used = true
		w.mtx.Lock()
		ok, decided := w.admitted, w.decided
		w.mtx.Unlock()
		if ok {
			admitted = append(admitted, ref)
		}
		if ok || !decided {
			open = append(open, ref)
		}
	}
	return admitted, open
}

// watch returns the watch of key and adds its directive on the first call. The
// build may never run if the peer or root is empty, or if the bus refuses the
// directive.
func (g *admissionGate) watch(ctx context.Context, key sourceRoot) *admissionWatch {
	// Reuse the watch from an earlier call.
	if w := g.watches[key]; w != nil {
		return w
	}
	w := &admissionWatch{release: func() {}, decided: true}
	g.watches[key] = w
	if g.peerID == "" || key.root == "" {
		return w
	}

	// Ask the bus whether the root is admitted for the session peer.
	di, ref, err := g.b.AddDirective(ctx, bldr_plugin.NewAdmitPluginRoot(g.peerID, key.pluginID, key.root), nil)
	if err != nil {
		return w
	}

	// Record the first answer and each later change, and wake the loop so it
	// updates the plugin's load.
	w.decided = false
	releaseState := di.AddStateCallback(func(idle bool, _ []error, vals []directive.AttachedValue) {
		// Store the new admission and wake only on a change.
		admitted := len(vals) != 0
		w.mtx.Lock()
		changed := w.admitted != admitted || (!w.decided && (idle || admitted))
		w.admitted = admitted
		w.decided = w.decided || idle || admitted
		w.mtx.Unlock()
		if changed {
			g.wake()
		}
	})
	w.release = func() {
		releaseState()
		ref.Release()
	}
	return w
}

// refused reports whether any build in refs may not run for pluginID. A pending
// build does not count as refused.
func (g *admissionGate) refused(ctx context.Context, pluginID string, refs []*manifest.ManifestRef) bool {
	_, open := g.admitted(ctx, pluginID, refs)
	return len(open) != len(refs)
}

// prune releases each watch that the last pass did not use, and clears the used
// marks before the next pass.
func (g *admissionGate) prune() {
	for key, w := range g.watches {
		if !w.used {
			w.release()
			delete(g.watches, key)
			continue
		}
		w.used = false
	}
}

// release releases every watch.
func (g *admissionGate) release() {
	for _, w := range g.watches {
		w.release()
	}
	clear(g.watches)
}

// manifestRoot returns the root a scheduler asks admission for.
func manifestRoot(ref *manifest.ManifestRef) string {
	return ref.GetManifestRef().GetRootRef().GetHash().MarshalString()
}

// artifactKeys returns the sorted artifact keys of refs, identifying a load.
func artifactKeys(refs []*manifest.ManifestRef) []string {
	keys := make([]string, 0, len(refs))
	for _, ref := range refs {
		keys = append(keys, manifest.NewManifestArtifactKey(ref.GetManifestRef()))
	}
	slices.Sort(keys)
	return keys
}
