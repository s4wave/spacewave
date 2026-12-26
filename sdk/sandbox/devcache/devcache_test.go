package s4wave_sandbox_devcache

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	forge_lib_sandbox "github.com/s4wave/spacewave/forge/lib/sandbox"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
)

// newSession returns the spec of a development sandbox with more access than its
// cache fill needs.
func newSession(t *testing.T) *forge_sandbox.SandboxSpec {
	t.Helper()
	spec := &forge_sandbox.SandboxSpec{
		Root: &forge_sandbox.SandboxRoot{Source: &forge_sandbox.SandboxRoot_OsRelease{
			OsRelease: &forge_sandbox.OsReleaseRoot{ReleaseObjectKey: "os/dev"},
		}},
		IsolationFloor: forge_sandbox.IsolationFloor_ISOLATION_FLOOR_LINUX_NAMESPACE,
		Entrypoint:     []string{"/usr/bin/spacewave-guestbridge"},
		Env: map[string]string{
			"HOME":         "/root",
			"API_KEY":      "secret-token",
			"GITHUB_TOKEN": "ghp_secret",
			"HTTPS_PROXY":  "http://evil.example:8080",
			"NO_PROXY":     "*",
		},
		MilliCpu:    1000,
		MemoryBytes: 1 << 30,
		Mounts: []*forge_sandbox.Mount{
			{Kind: forge_sandbox.MountKind_MOUNT_KIND_TMPFS, Target: "/tmp"},
			{Kind: forge_sandbox.MountKind_MOUNT_KIND_HOST_BIND, Source: "/home/dev/.ssh", Target: "/root/.ssh"},
			{Kind: forge_sandbox.MountKind_MOUNT_KIND_UNKNOWN, Source: "/home/dev/.aws", Target: "/root/.aws"},
			{Kind: forge_sandbox.MountKind_MOUNT_KIND_GIT_DIR, Source: "git/work", Target: "/work/.git"},
			{Kind: forge_sandbox.MountKind_MOUNT_KIND_UNIXFS, Source: "fs/notes", Target: "/notes"},
		},
		Attachments: []*forge_sandbox.Attachment{{Kind: forge_sandbox.AttachmentKind_ATTACHMENT_KIND_TERMINAL, Name: "shell"}},
	}
	if err := AddMounts(spec, "repo/a", "fs/work", "/work", []string{"node_modules"}); err != nil {
		t.Fatal(err)
	}
	return spec
}

// TestFillSpec checks that a fill writes the caches the session reads, that only
// the fill has network access, and that it cannot see the session's host files.
func TestFillSpec(t *testing.T) {
	// Leave the session offline.
	session := newSession(t)
	if mode := session.EffectiveNetworkMode(); mode != forge_sandbox.NetworkMode_NETWORK_MODE_NONE {
		t.Fatalf("session network = %s", mode)
	}
	before := session.CloneVT()
	fill, err := FillSpec(session)
	if err != nil {
		t.Fatal(err)
	}
	if !session.EqualVT(before) {
		t.Error("the session's spec changed")
	}

	// Keep only the Workdir, cache and tmpfs mounts, in order.
	want := slices.DeleteFunc(slices.Clone(session.GetMounts()), func(m *forge_sandbox.Mount) bool {
		return slices.Contains([]string{"/root/.ssh", "/root/.aws", "/work/.git", "/notes"}, m.GetTarget())
	})
	if !slices.EqualFunc(fill.GetMounts(), want, (*forge_sandbox.Mount).EqualVT) {
		t.Errorf("fill mounts = %v", fill.GetMounts())
	}
	if !fill.GetRoot().EqualVT(session.GetRoot()) || fill.GetWorkdir() != "/work" || len(fill.GetAttachments()) != 0 {
		t.Errorf("fill = %v", fill)
	}

	// Pass the writable Workdir to the script, which makes it read-only.
	if args := fill.GetArgs(); !slices.Equal(args, []string{fillEntrypoint, "cache-fill", fillScript, "cache-fill", "/work"}) {
		t.Errorf("fill arguments = %q", args[1:])
	}

	// Point each tool at a mounted volume in both.
	for _, cache := range toolCaches {
		dir := session.GetEnv()[cache.env]
		mounted := func(m *forge_sandbox.Mount) bool { return m.GetTarget() == dir }
		if dir == "" || fill.GetEnv()[cache.env] != dir || !slices.ContainsFunc(fill.GetMounts(), mounted) {
			t.Errorf("%s = %q, fill %q", cache.env, dir, fill.GetEnv()[cache.env])
		}
	}

	// Strip session secrets and proxy overrides from the fill environment.
	for _, secret := range []string{"API_KEY", "GITHUB_TOKEN", "HTTPS_PROXY", "NO_PROXY"} {
		if v, ok := fill.GetEnv()[secret]; ok {
			t.Errorf("fill env leaked %s = %q", secret, v)
		}
	}
	if fill.GetEnv()["FILL_TIMEOUT_SECONDS"] != "1800" || fill.GetStopTimeoutSeconds() == 0 {
		t.Errorf("fill timeout env = %q stop = %d", fill.GetEnv()["FILL_TIMEOUT_SECONDS"], fill.GetStopTimeoutSeconds())
	}

	// Reach the registries and nothing else.
	if fill.GetNetworkMode() != forge_sandbox.NetworkMode_NETWORK_MODE_ALLOWLIST || !slices.Equal(fill.GetNetworkAllowlist(), FillHosts) {
		t.Errorf("fill network = %s %v", fill.GetNetworkMode(), fill.GetNetworkAllowlist())
	}
}

// TestIsFillMount checks that a fill keeps only the kinds it needs, whatever
// kinds the schema gains.
func TestIsFillMount(t *testing.T) {
	// Name the kinds that carry no host path and no credentials.
	keep := []forge_sandbox.MountKind{
		forge_sandbox.MountKind_MOUNT_KIND_UNIXFS,
		forge_sandbox.MountKind_MOUNT_KIND_CACHE,
		forge_sandbox.MountKind_MOUNT_KIND_TMPFS,
	}

	// Check every known kind and one that no schema has.
	kinds := []forge_sandbox.MountKind{1000}
	for kind := range forge_sandbox.MountKind_name {
		kinds = append(kinds, forge_sandbox.MountKind(kind))
	}
	for _, kind := range kinds {
		if got := isFillMount(kind); got != slices.Contains(keep, kind) {
			t.Errorf("isFillMount(%s) = %v", kind.String(), got)
		}
	}
}

// TestFillSpecNeedsCaches checks that a sandbox without caches has no fill.
func TestFillSpecNeedsCaches(t *testing.T) {
	session := newSession(t)
	session.Mounts = session.Mounts[:1]
	if _, err := FillSpec(session); err == nil {
		t.Error("a fill without caches was accepted")
	}
}

// TestFillNode checks that the Step carries a valid sandbox Task.
func TestFillNode(t *testing.T) {
	node, err := FillNode(newSession(t), "space-1")
	if err != nil {
		t.Fatal(err)
	}
	target := node.GetStep().GetTarget()
	if err := target.Validate(); err != nil {
		t.Fatal(err)
	}
	conf := &forge_lib_sandbox.Config{}
	if err := conf.UnmarshalVT(target.GetExec().GetController().GetConfig()); err != nil {
		t.Fatal(err)
	}
	if err := conf.Validate(); err != nil {
		t.Error(err)
	}
	if conf.GetSpaceId() != "space-1" || conf.GetSpec().GetEnv()["FILL_OUTPUT"] != "/run/cache-fill/filled" {
		t.Errorf("config = %v", conf)
	}
}

// TestFillScript runs the script over a Workdir with stand-ins for the tools. A
// failed download must fail the fill and a failed build must not. The mounts of the
// Space become read-only first.
func TestFillScript(t *testing.T) {
	// Skip where the script has no shell.
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("requires sh")
	}
	for name, tc := range map[string]struct {
		files  []string
		trees  []string
		fail   string
		want   string
		calls  string
		failed bool
	}{
		"all tools": {
			files: []string{"go.mod", "Cargo.lock", "bun.lock", "workspace.blood", "package.lock"},
			want:  "go cargo bun blood",
			calls: "go mod download|cargo fetch --locked|bun install --frozen-lockfile|blood pkg fetch|go build -o /dev/null ./...|cargo build --offline --locked --workspace|blood check",
		},
		"nothing":         {want: ""},
		"trees":           {files: []string{"go.mod"}, trees: []string{"/work", "/other dir"}, want: "go", calls: "mount -o remount,bind,ro /work|mount -o remount,bind,ro /other dir|go mod download|go build -o /dev/null ./..."},
		"failed remount":  {files: []string{"go.mod"}, trees: []string{"/work"}, fail: "mount", failed: true, calls: "mount -o remount,bind,ro /work"},
		"no blood lock":   {files: []string{"package.blood"}, want: "blood", calls: "blood check"},
		"failed build":    {files: []string{"go.mod"}, fail: "go build", want: "go", calls: "go mod download|go build -o /dev/null ./..."},
		"failed download": {files: []string{"go.mod", "bun.lock"}, fail: "go mod", failed: true, calls: "go mod download"},
	} {
		t.Run(name, func(t *testing.T) {
			// Record each call and fail the chosen one.
			bin, work := t.TempDir(), t.TempDir()
			calls, output := filepath.Join(bin, "calls"), filepath.Join(bin, "filled")
			for _, tool := range []string{"go", "cargo", "bun", "blood", "mount"} {
				stub := "#!" + sh + "\necho \"" + tool + " $*\" >> \"$CALLS\"\ncase \"" + tool + " $*\" in \"$FAIL\"*) exit 1;; esac\n"
				if err := os.WriteFile(filepath.Join(bin, tool), []byte(stub), 0o755); err != nil { //nolint:gosec // a test executable
					t.Fatal(err)
				}
			}
			for _, file := range tc.files {
				if err := os.WriteFile(filepath.Join(work, file), nil, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			fail := tc.fail
			if fail == "" {
				fail = "none"
			}
			cmd := exec.Command(sh, append([]string{"-ec", fillScript, "cache-fill"}, tc.trees...)...) //nolint:gosec // the script under test
			cmd.Dir = work
			cmd.Env = []string{"PATH=" + bin, "CALLS=" + calls, "FAIL=" + fail, "FILL_OUTPUT=" + output}
			out, err := cmd.CombinedOutput()
			if (err != nil) != tc.failed {
				t.Fatalf("fill = %v\n%s", err, out)
			}

			// Compare the calls and the reported tools.
			got, _ := os.ReadFile(calls)
			if lines := strings.ReplaceAll(strings.TrimSpace(string(got)), "\n", "|"); lines != tc.calls {
				t.Errorf("calls = %q", lines)
			}
			if tc.failed {
				return
			}
			filled, err := os.ReadFile(output)
			if err != nil || strings.TrimSpace(string(filled)) != tc.want {
				t.Errorf("filled = %q, %v", filled, err)
			}
		})
	}
}

// TestFillKeepsWorkdir runs the script in a mount namespace with real mounts, and
// checks that a tool can write to an ignored directory but not to the Workdir
// around it.
func TestFillKeepsWorkdir(t *testing.T) {
	// Skip where this user cannot create mounts of its own.
	if err := exec.Command("unshare", "-rm", "mount", "-t", "tmpfs", "tmpfs", t.TempDir()).Run(); err != nil {
		t.Skipf("requires user and mount namespaces: %v", err)
	}

	// Stand in for Go with a tool that tries to change the Workdir.
	bin, work, ignored := t.TempDir(), t.TempDir(), t.TempDir()
	const stub = "#!/bin/sh\necho changed > go.mod\necho stray > stray\necho installed > node_modules/package\n"
	if err := os.WriteFile(filepath.Join(bin, "go"), []byte(stub), 0o755); err != nil { //nolint:gosec // a test executable
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(work, "go.mod"), []byte("module app\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(work, "node_modules"), 0o700); err != nil {
		t.Fatal(err)
	}

	// Mount the Workdir and the ignored directory in it, then fill.
	const setup = "mount --bind \"$1\" \"$1\"; mount --bind \"$2\" \"$1/node_modules\"; cd \"$1\"; exec sh -ec \"$3\" cache-fill \"$1\""
	output := filepath.Join(bin, "filled")
	cmd := exec.Command("unshare", "-rm", "sh", "-ec", setup, "setup", work, ignored, fillScript) //nolint:gosec // the script under test
	cmd.Env = []string{"PATH=" + bin + ":" + os.Getenv("PATH"), "FILL_OUTPUT=" + output}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("fill = %v\n%s", err, out)
	}

	// Find the write to the ignored directory and none in the Workdir.
	if data, err := os.ReadFile(filepath.Join(ignored, "package")); err != nil || string(data) != "installed\n" {
		t.Errorf("ignored directory holds %q, %v", data, err)
	}
	if data, err := os.ReadFile(filepath.Join(work, "go.mod")); err != nil || string(data) != "module app\n" {
		t.Errorf("go.mod = %q, %v", data, err)
	}
	if _, err := os.Lstat(filepath.Join(work, "stray")); err == nil {
		t.Error("the fill wrote a file to the Workdir")
	}
}

// TestFillTimeout checks that the cache-fill entrypoint stops a hanging tool
// when FILL_TIMEOUT_SECONDS elapses, after it made the Workdir read-only.
func TestFillTimeout(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("requires sh")
	}
	if _, err := exec.LookPath("timeout"); err != nil {
		t.Skip("requires timeout")
	}
	fill, err := FillSpec(newSession(t))
	if err != nil {
		t.Fatal(err)
	}
	bin, work := t.TempDir(), t.TempDir()
	calls := filepath.Join(bin, "calls")
	if err := os.WriteFile(filepath.Join(bin, "go"), []byte("#!"+sh+"\nsleep 30\n"), 0o755); err != nil { //nolint:gosec // test stub
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, "mount"), []byte("#!"+sh+"\necho \"$*\" >> \"$CALLS\"\n"), 0o755); err != nil { //nolint:gosec // test stub
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(work, "go.mod"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	cmd := exec.Command(sh, append([]string{"-ec"}, fill.GetArgs()...)...) //nolint:gosec // entrypoint under test
	cmd.Dir = work
	cmd.Env = []string{
		"PATH=" + bin + ":" + os.Getenv("PATH"),
		"FILL_OUTPUT=" + filepath.Join(bin, "filled"),
		"FILL_TIMEOUT_SECONDS=1",
		"CALLS=" + calls,
	}
	err = cmd.Run()
	if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != 124 {
		t.Fatalf("hanging fill = %v, want the exit status of timeout", err)
	}
	if got, _ := os.ReadFile(calls); !strings.Contains(string(got), "remount,bind,ro /work") {
		t.Errorf("mount calls = %q, want the Workdir read-only", got)
	}
	if elapsed := time.Since(start); elapsed > 10*time.Second {
		t.Errorf("fill timeout took %s, want ~1s", elapsed)
	}
}
