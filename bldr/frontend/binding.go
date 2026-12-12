package bldr_frontend

import (
	"net/url"
	"strings"

	"github.com/pkg/errors"
)

// EntrypointRoutePrefix is the route the project frontend redirects to the
// serving compiler session of a bound entrypoint.
const EntrypointRoutePrefix = "/b/fe/entrypoint/"

// ViewWrapperRoutePrefix is the virtual module prefix served inside a compiler
// session that wraps each configured entrypoint in a self-accepting boundary.
const ViewWrapperRoutePrefix = "@bldr-view/"

// Path returns the stable route of the bound entrypoint. It escapes each
// segment of the entrypoint and keeps the separators.
func (b *Binding) Path() (string, error) {
	// Require an entrypoint, then escape each segment.
	entrypoint := b.GetEntrypoint()
	if entrypoint == "" {
		return "", errors.New("frontend binding has no entrypoint")
	}
	segments := strings.Split(entrypoint, "/")
	for i, segment := range segments {
		segments[i] = url.PathEscape(segment)
	}
	return EntrypointRoutePrefix + strings.Join(segments, "/"), nil
}
