//go:build !js

package proxy

import (
	"context"
	"sort"
	"sync"

	"github.com/pkg/errors"
	"github.com/sirupsen/logrus"
)

// poolMember holds one mounted target's Client and its isolated lifecycle cancelers.
type poolMember struct {
	// target is the parsed endpoint mounted under this slot.
	target RuntimeTarget
	// client owns the isolated transport, SRPC mux, and optional local ReadOnlyPool.
	client *Client
	// cancelMount aborts an in-flight Mount dial if Unmount/CloseAll runs first.
	cancelMount context.CancelFunc
	// cancelReconnect stops any background reconnect goroutine when unmounted.
	cancelReconnect context.CancelFunc
}

// Pool manages multiple concurrent RuntimeTarget connections in one workspace
// shell (e.g. local Mac unix:// + remote forge ssh:// + LAN quic://),
// implementing MultiTargetWorkspace.tla so each target has an isolated failure
// domain and remote targets never touch local s4db files.
type Pool struct {
	// le logs per-target mount, focus, reconnect, and unmount transitions.
	le *logrus.Entry
	// mtx guards members and activeView.
	mtx sync.RWMutex
	// members maps normalized RuntimeTarget.Raw URIs to mounted slots.
	members map[string]*poolMember
	// activeView names the currently focused mounted target URI, or "".
	activeView string
}

// NewPool constructs an empty multi-target workspace Pool.
func NewPool(le *logrus.Entry) *Pool {
	if le == nil {
		le = logrus.NewEntry(logrus.StandardLogger())
	}
	return &Pool{
		le:      le,
		members: make(map[string]*poolMember),
	}
}

// Mount attaches target concurrently alongside any already-mounted targets.
// The first mounted target becomes the focused activeView automatically.
func (p *Pool) Mount(ctx context.Context, target RuntimeTarget) error {
	// Reject empty URIs and return cleanly when target is already attached.
	if target.Raw == "" {
		return errors.New("runtime target URI is required")
	}
	p.mtx.Lock()
	if existing, exists := p.members[target.Raw]; exists {
		alreadyAttached := existing.client.State().Phase == PhaseAttached
		p.mtx.Unlock()
		if alreadyAttached {
			return nil
		}
		return errors.Errorf("runtime target %q is already mounting or reconnecting", target.Raw)
	}
	dialCtx, cancelMount := context.WithCancel(ctx)
	member := &poolMember{
		target:      target,
		client:      NewClient(p.le.WithField("target", target.Raw)),
		cancelMount: cancelMount,
	}
	p.members[target.Raw] = member
	p.mtx.Unlock()
	defer cancelMount()

	// Dial outside p.mtx so a slow remote target never blocks local target traffic.
	if err := member.client.Attach(dialCtx, target); err != nil {
		p.mtx.Lock()
		if cur, ok := p.members[target.Raw]; ok && cur == member {
			delete(p.members, target.Raw)
			if p.activeView == target.Raw {
				p.activeView = p.pickNextActiveLocked(target.Raw)
			}
		}
		p.mtx.Unlock()
		member.client.Disconnect()
		_ = member.client.CloseLocalPool()
		return err
	}

	// Verify the slot was not unmounted mid-dial; otherwise tear down to prevent leaks.
	p.mtx.Lock()
	cur, stillPresent := p.members[target.Raw]
	if !stillPresent || cur != member {
		p.mtx.Unlock()
		member.client.Disconnect()
		_ = member.client.CloseLocalPool()
		return context.Canceled
	}
	if p.activeView == "" {
		p.activeView = target.Raw
	}
	p.mtx.Unlock()
	return nil
}

// Focus switches activeView to an already-mounted target URI without affecting
// any other target's connection state.
func (p *Pool) Focus(targetRaw string) error {
	// Require the target to be mounted and either attached or reconnecting.
	p.mtx.Lock()
	defer p.mtx.Unlock()
	member, ok := p.members[targetRaw]
	if !ok {
		return errors.Errorf("runtime target %q is not mounted", targetRaw)
	}
	phase := member.client.State().Phase
	if phase != PhaseAttached && phase != PhaseReconnecting {
		return errors.Errorf("runtime target %q cannot be focused in phase %s", targetRaw, phase)
	}
	p.activeView = targetRaw
	return nil
}

// Unmount disconnects targetRaw, releases its local ReadOnlyPool if any, and
// shifts activeView to another mounted target (or "") when targetRaw was focused.
func (p *Pool) Unmount(targetRaw string) {
	// Detach the member from the pool under p.mtx before closing outside the lock.
	p.mtx.Lock()
	member, ok := p.members[targetRaw]
	if ok {
		delete(p.members, targetRaw)
		if p.activeView == targetRaw {
			p.activeView = p.pickNextActiveLocked(targetRaw)
		}
	}
	p.mtx.Unlock()
	if !ok {
		return
	}

	// Cancel any in-flight mount or reconnect loop and close transport + read-only handles.
	if member.cancelMount != nil {
		member.cancelMount()
	}
	if member.cancelReconnect != nil {
		member.cancelReconnect()
	}
	member.client.Disconnect()
	_ = member.client.CloseLocalPool()
}

// ReconnectTarget transitions targetRaw into PhaseReconnecting and re-dials it
// asynchronously in its own goroutine without disturbing any other mounted target.
// Returns a channel that closes once reconnect succeeds or ctx is cancelled.
func (p *Pool) ReconnectTarget(ctx context.Context, targetRaw string) (<-chan error, error) {
	// Look up the target and stop any prior reconnect loop for this slot.
	p.mtx.Lock()
	member, ok := p.members[targetRaw]
	if !ok {
		p.mtx.Unlock()
		return nil, errors.Errorf("runtime target %q is not mounted", targetRaw)
	}
	if member.cancelReconnect != nil {
		member.cancelReconnect()
	}

	// Install the new reconnect context and snapshot the target handle.
	recCtx, cancel := context.WithCancel(ctx)
	member.cancelReconnect = cancel
	target := member.target
	client := member.client
	p.mtx.Unlock()

	// Run fsnotify reconnect for unix:// or bounded backoff redial for ssh/quic.
	done := make(chan error, 1)
	go func() {
		defer close(done)
		if target.Scheme == TargetSchemeUnix {
			done <- client.WaitReconnectUnix(recCtx, target)
			return
		}
		done <- client.reconnectRemote(recCtx, target)
	}()
	return done, nil
}

// Client returns the proxy.Client for targetRaw, or nil if not mounted.
func (p *Pool) Client(targetRaw string) *Client {
	p.mtx.RLock()
	defer p.mtx.RUnlock()
	if m, ok := p.members[targetRaw]; ok {
		return m.client
	}
	return nil
}

// FocusedClient returns the proxy.Client of the currently focused target, or nil.
func (p *Pool) FocusedClient() *Client {
	p.mtx.RLock()
	defer p.mtx.RUnlock()
	if m, ok := p.members[p.activeView]; ok {
		return m.client
	}
	return nil
}

// ActiveTarget returns the URI of the currently focused target, or "".
func (p *Pool) ActiveTarget() string {
	p.mtx.RLock()
	defer p.mtx.RUnlock()
	return p.activeView
}

// Snapshot returns a deterministic sorted snapshot of every mounted target.
func (p *Pool) Snapshot() []TargetSnapshot {
	// Copy member references under RLock so State()/ReadPlane() run lock-free.
	p.mtx.RLock()
	active := p.activeView
	list := make([]*poolMember, 0, len(p.members))
	for _, m := range p.members {
		list = append(list, m)
	}
	p.mtx.RUnlock()

	// Build sorted TargetSnapshot entries matching MultiTargetWorkspace.tla.
	out := make([]TargetSnapshot, 0, len(list))
	for _, m := range list {
		out = append(out, TargetSnapshot{
			Target:    m.target,
			State:     m.client.State(),
			ReadPlane: m.client.ReadPlane(),
			Focused:   m.target.Raw == active,
		})
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].Target.Raw < out[j].Target.Raw
	})
	return out
}

// CloseAll unmounts and closes every mounted target cleanly.
func (p *Pool) CloseAll() {
	// Detach every member under lock, then tear each down outside p.mtx.
	p.mtx.Lock()
	members := make([]*poolMember, 0, len(p.members))
	for k, m := range p.members {
		members = append(members, m)
		delete(p.members, k)
	}
	p.activeView = ""
	p.mtx.Unlock()

	// Cancel in-flight mounts, reconnect loops, and close every client and local pool.
	for _, m := range members {
		if m.cancelMount != nil {
			m.cancelMount()
		}
		if m.cancelReconnect != nil {
			m.cancelReconnect()
		}
		m.client.Disconnect()
		_ = m.client.CloseLocalPool()
	}
}

// pickNextActiveLocked chooses a deterministic remaining mounted target URI.
func (p *Pool) pickNextActiveLocked(excluding string) string {
	// Collect mounted targets eligible to take workspace focus.
	var candidates []string
	for raw, m := range p.members {
		if raw == excluding {
			continue
		}
		phase := m.client.State().Phase
		if phase == PhaseAttached || phase == PhaseReconnecting {
			candidates = append(candidates, raw)
		}
	}
	if len(candidates) == 0 {
		return ""
	}
	sort.Strings(candidates)
	return candidates[0]
}
