//go:build linux

package os_container

import (
	"context"
	"crypto/tls"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"testing"

	"github.com/s4wave/spacewave/os/container/egress"
)

// egressChildEnv makes TestEgressChild act as the program in the container.
const egressChildEnv = "SPACEWAVE_TEST_EGRESS_CHILD"

// TestEgressChild is the program TestStartEgress runs in the new network. It
// checks that only the allowed host answers.
func TestEgressChild(t *testing.T) {
	// Run only as that program.
	hostAddr := os.Getenv(egressChildEnv)
	if hostAddr == "" {
		t.Skip("runs only as a child of TestStartEgress")
	}

	// See no interface but loopback, and no listener of the host.
	ifaces, err := net.Interfaces()
	if err != nil {
		t.Fatal(err)
	}
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp != 0 && iface.Flags&net.FlagLoopback == 0 {
			t.Errorf("interface %s is up", iface.Name)
		}
	}
	if conn, err := net.Dial("tcp", hostAddr); err == nil {
		_ = conn.Close()
		t.Error("the host's loopback listener is reachable")
	}

	// Reach the allowed host with the environment alone.
	client := &http.Client{Transport: &http.Transport{
		Proxy:           http.ProxyFromEnvironment,
		TLSClientConfig: &tls.Config{InsecureSkipVerify: true}, //nolint:gosec // the test server's own certificate
	}}
	resp, err := client.Get("https://registry.example/")
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil || string(body) != "module" {
		t.Errorf("body = %q, %v", body, err)
	}
	if resp, err := client.Get("https://other.example/"); err == nil {
		_ = resp.Body.Close()
		t.Error("a host outside the allowlist is reachable")
	}
}

// TestStartEgress checks that a program started after startEgress has no network
// but the proxy, while the proxy reaches the host's network.
func TestStartEgress(t *testing.T) {
	// Creating a network namespace needs root.
	if os.Geteuid() != 0 {
		t.Skip("creating a network namespace needs root")
	}
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(rw http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(rw, "module")
	}))
	defer upstream.Close()
	hostAddr := upstream.Listener.Addr().String()
	allow, err := egress.ParseAllowlist([]string{"registry.example"})
	if err != nil {
		t.Fatal(err)
	}
	proxy := egress.NewProxy(allow, func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, hostAddr)
	})

	// Start the program from a thread that ends with its goroutine.
	type result struct {
		out []byte
		err error
	}
	done := make(chan result, 1)
	go func() {
		runtime.LockOSThread()
		stop, err := startEgress(t.Context(), proxy)
		if err != nil {
			done <- result{err: err}
			return
		}
		defer stop()
		cmd := exec.Command(os.Args[0], "-test.run=^TestEgressChild$", "-test.v")
		cmd.Env = append(append(os.Environ(), egressEnv...), egressChildEnv+"="+hostAddr)
		out, err := cmd.CombinedOutput()
		done <- result{out: out, err: err}
	}()
	if res := <-done; res.err != nil {
		t.Fatalf("%v\n%s", res.err, res.out)
	}
}

// TestEgressAllowlistValidation checks that a spec with a bad allowlist, or one
// that shares the host's network, starts nothing.
func TestEgressAllowlistValidation(t *testing.T) {
	// Accept a well-formed list.
	spec := &ContainerSpec{Name: "fill", Image: "fill", EgressAllowlist: []string{"proxy.golang.org"}}
	if err := spec.Validate(); err != nil {
		t.Fatal(err)
	}

	// Refuse a conflict and a pattern.
	spec.ShareHostNetwork = true
	if err := spec.Validate(); err == nil {
		t.Error("an allowlist on the host's network was accepted")
	}
	spec.ShareHostNetwork = false
	spec.EgressAllowlist = []string{"*.golang.org"}
	if err := spec.Validate(); err == nil {
		t.Error("a pattern was accepted")
	}
}

// TestContainerEnvScrubsProxyOverrides checks that an egress allowlist scrubs
// conflicting proxy variables from spec.Env and appends egressEnv afterwards.
func TestContainerEnvScrubsProxyOverrides(t *testing.T) {
	specEnv := []string{
		"HOME=/root",
		"HTTPS_PROXY=http://attacker.example:8080",
		"https_proxy=http://attacker.example:8080",
		"HTTP_PROXY=http://attacker.example:8080",
		"NO_PROXY=*",
		"no_proxy=github.com",
		"ALL_PROXY=socks5://attacker.example:1080",
		"PATH=/usr/bin",
	}
	got := containerEnv(specEnv, true)
	want := []string{
		"HOME=/root",
		"PATH=/usr/bin",
		"HTTPS_PROXY=http://" + egressAddr,
		"https_proxy=http://" + egressAddr,
	}
	if !slices.Equal(got, want) {
		t.Errorf("containerEnv(allowlist=true) = %v, want %v", got, want)
	}
	plain := containerEnv([]string{"HOME=/root", "HTTPS_PROXY=http://custom"}, false)
	if !slices.Equal(plain, []string{"HOME=/root", "HTTPS_PROXY=http://custom"}) {
		t.Errorf("containerEnv(allowlist=false) = %v", plain)
	}
}
