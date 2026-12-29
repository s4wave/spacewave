package resource_server

import "context"

// CallerScope identifies the caller stamped on an incoming Resource RPC
// context. A nil scope or one with Unrestricted set represents a trusted
// caller (host, page, or host-set plugin) that may name any generation. Any
// other scope restricts the caller to generations opened with the same
// CallerID and BindingKey.
type CallerScope struct {
	// CallerID identifies the calling principal, such as a plugin ID.
	CallerID string
	// BindingKey scopes the caller to one binding, such as a Space.
	BindingKey string
	// Unrestricted marks a caller that may name any generation, such as a
	// plugin in the host set.
	Unrestricted bool
}

// callerScopeKey is the context key for CallerScope.
type callerScopeKey struct{}

// WithCallerScope returns ctx carrying scope for ResourceServer admission.
// Passing nil clears any inherited caller scope.
func WithCallerScope(ctx context.Context, scope *CallerScope) context.Context {
	return context.WithValue(ctx, callerScopeKey{}, scope)
}

// CallerScopeFromContext returns the CallerScope stamped on ctx, or nil when
// no caller scope was attached.
func CallerScopeFromContext(ctx context.Context) *CallerScope {
	scope, _ := ctx.Value(callerScopeKey{}).(*CallerScope)
	return scope
}
