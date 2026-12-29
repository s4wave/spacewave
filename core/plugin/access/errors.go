package plugin_access

import "github.com/pkg/errors"

// ErrPluginCallerDenied is returned when the closed plugin access table refuses
// a call from a plugin outside the host set.
var ErrPluginCallerDenied = errors.New("not available to a plugin outside the host set")
