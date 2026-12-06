package bldr_frontend

import (
	"net/url"
	"strings"
	"testing"
)

// TestRouteService keeps each attachment's modules on its originating service.
func TestRouteService(t *testing.T) {
	for _, service := range []string{
		"devtool/" + SRPCFrontendServiceID,
		"plugin/spacewave-core/frontend/author/" + SRPCFrontendServiceID,
	} {
		got, err := RouteService(ServiceRoutePrefix(service) + "session/Viewer.tsx")
		if err != nil || got != service {
			t.Fatalf("routed %q to %q: %v", service, got, err)
		}
	}
	got, err := RouteService("/b/fe/session/Viewer.tsx")
	if err != nil || got != "devtool/"+SRPCFrontendServiceID {
		t.Fatalf("ordinary development route changed: %q %v", got, err)
	}
	for _, invalid := range []string{
		"/b/fe/rpc/invalid/session/module.js",
		ServiceRoutePrefix("plugin/spacewave-core/private.Service") + "session/module.js",
		ServiceRoutePrefix("devtool/" + SRPCFrontendServiceID),
	} {
		if _, err := RouteService(invalid); err == nil {
			t.Fatalf("accepted invalid module route %q", invalid)
		}
	}
}

// TestBindingPath keeps a bound entrypoint addressable at the route the
// project frontend decodes, whatever characters its path segments contain.
func TestBindingPath(t *testing.T) {
	const entrypoint = "plugin/notes/Note Viewer#1?.tsx"
	got, err := (&Binding{Entrypoint: entrypoint}).Path()
	if err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(got)
	if err != nil || u.RawQuery != "" || u.Fragment != "" {
		t.Fatalf("path %q does not parse as one path: %v", got, err)
	}
	if decoded, ok := strings.CutPrefix(u.Path, EntrypointRoutePrefix); !ok || decoded != entrypoint {
		t.Fatalf("path %q decodes to %q", got, u.Path)
	}
	if _, err := (&Binding{}).Path(); err == nil {
		t.Fatal("accepted a binding with no entrypoint")
	}
}
