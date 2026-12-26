package forge_hostaccess

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestPolicyFromEnvGrantsOnlyWhatIsListed reads one Worker's environment and
// checks each kind of host access against it, then against no Policy at all.
func TestPolicyFromEnvGrantsOnlyWhatIsListed(t *testing.T) {
	// Grant one of each kind of access.
	t.Setenv(EnvDockerPath, "/usr/bin/podman")
	t.Setenv(EnvReadPaths, "/srv/in/:relative")
	t.Setenv(EnvWritePaths, "/srv/out")
	t.Setenv(EnvDevices, "/dev/kvm")
	t.Setenv(EnvBuildDirs, "/srv/skiffos")
	t.Setenv(EnvNetworks, "host, lab")
	t.Setenv("DOCKER_HOST", "unix:///run/worker.sock")
	p := FromEnv()

	// The listed access is granted, and asking for the Worker's own values is
	// not a change.
	for name, err := range map[string]error{
		"docker":      p.CheckDockerCLI("/usr/bin/podman", map[string]string{"DOCKER_HOST": "unix:///run/worker.sock"}),
		"docker none": p.CheckDockerCLI("", nil),
		"read":        p.CheckRead("/srv/in"),
		"read write":  p.CheckRead("/srv/out"),
		"write":       p.CheckWrite("/srv/out"),
		"device":      p.CheckDevice("/dev/kvm"),
		"build":       p.CheckBuildDir("/srv/skiffos"),
		"network":     p.CheckNetwork("lab"),
	} {
		if err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}

	// Everything else is refused, and an absent Policy refuses all of it.
	var none *Policy
	for name, err := range map[string]error{
		"docker path":  p.CheckDockerCLI("/tmp/docker", nil),
		"docker env":   p.CheckDockerCLI("", map[string]string{"DOCKER_HOST": "tcp://elsewhere:2375"}),
		"unset env":    p.CheckDockerCLI("", map[string]string{"LD_PRELOAD": "/tmp/x.so"}),
		"read":         p.CheckRead("/etc"),
		"read below":   p.CheckRead("/srv/in/../../etc"),
		"relative":     p.CheckRead("relative"),
		"write read":   p.CheckWrite("/srv/in"),
		"device":       p.CheckDevice("/dev/sda"),
		"build":        p.CheckBuildDir("/srv/out"),
		"network":      p.CheckNetwork("container:other"),
		"none docker":  none.CheckDockerCLI("/usr/bin/podman", nil),
		"none read":    none.CheckRead("/srv/in"),
		"none write":   none.CheckWrite("/srv/out"),
		"none device":  none.CheckDevice("/dev/kvm"),
		"none build":   none.CheckBuildDir("/srv/skiffos"),
		"none network": none.CheckNetwork("host"),
	} {
		if !errors.Is(err, ErrDenied) {
			t.Errorf("%s: err = %v, want ErrDenied", name, err)
		}
	}
}

// TestPolicyRefusesPathsBelowWritableOnes refuses each kind of listed path
// below a directory that jobs may write, and grants the paths beside it.
func TestPolicyRefusesPathsBelowWritableOnes(t *testing.T) {
	// List paths of every kind below a write path and below a build directory.
	p := &Policy{
		ReadPaths:  []string{"/", "/srv/out/read", "/srv/src/read", "/srv/out2/read"},
		WritePaths: []string{"/srv/out", "/srv/out/write", "/srv/src/write", "/srv/out3"},
		Devices:    []string{"/srv/out/device", "/srv/src/device", "/dev/kvm"},
		BuildDirs:  []string{"/srv/src", "/srv/out/build", "/srv/src/build"},
	}

	// Each nested path is refused with an error that names both paths.
	for path, err := range map[string]error{
		"/srv/out/read":   p.CheckRead("/srv/out/read"),
		"/srv/src/read":   p.CheckRead("/srv/src/read"),
		"/srv/out/write":  p.CheckWrite("/srv/out/write"),
		"/srv/src/write":  p.CheckWrite("/srv/src/write"),
		"/srv/out/device": p.CheckDevice("/srv/out/device"),
		"/srv/src/device": p.CheckDevice("/srv/src/device"),
		"/srv/out/build":  p.CheckBuildDir("/srv/out/build"),
		"/srv/src/build":  p.CheckBuildDir("/srv/src/build"),
	} {
		parent := path[:len("/srv/out")]
		if !errors.Is(err, ErrDenied) || !strings.Contains(err.Error(), `"`+path+`"`) || !strings.Contains(err.Error(), `"`+parent+`"`) {
			t.Errorf("%s: err = %v, want ErrDenied naming it and %s", path, err, parent)
		}
	}

	// The writable directories themselves and unrelated paths stay granted,
	// also one whose name starts with a writable directory's.
	for name, err := range map[string]error{
		"read root":     p.CheckRead("/"),
		"read writable": p.CheckRead("/srv/out"),
		"read sibling":  p.CheckRead("/srv/out2/read"),
		"write":         p.CheckWrite("/srv/out"),
		"write sibling": p.CheckWrite("/srv/out3"),
		"device":        p.CheckDevice("/dev/kvm"),
		"build":         p.CheckBuildDir("/srv/src"),
	} {
		if err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}

	// A writable filesystem root has every other path below it.
	p.WritePaths = []string{"/"}
	if err := p.CheckRead("/srv/out2/read"); !errors.Is(err, ErrDenied) {
		t.Errorf("read below a writable root: err = %v, want ErrDenied", err)
	}
	if err := p.CheckWrite("/"); !errors.Is(err, ErrDenied) {
		t.Errorf("write root: err = %v, want ErrDenied", err)
	}
}

// TestPolicyFollowsLinksInListedPaths refuses a listed path that leads through
// a writable directory by a link, wherever the link ends, and grants links
// that stay clear of one.
func TestPolicyFollowsLinksInListedPaths(t *testing.T) {
	// Lay out a writable directory reached by a link, and links beside it.
	root := t.TempDir()
	at := func(name string) string { return filepath.Join(root, name) }
	for _, dir := range []string{"out/sub", "safe/sub", "src/sub"} {
		if err := os.MkdirAll(at(dir), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for name, target := range map[string]string{
		"writable": at("out"),
		"into":     at("out/sub"),
		"relative": "out/sub",
		"parent":   at("out"),
		"chain":    at("into"),
		"source":   at("src/sub"),
		"clear":    at("safe/sub"),
		"loop":     at("loop"),
		// A job's own link leads back out of the writable directory.
		"out/escape": at("safe"),
		"through":    at("out/escape/sub"),
	} {
		if err := os.Symlink(target, at(name)); err != nil {
			t.Fatal(err)
		}
	}
	p := &Policy{WritePaths: []string{at("writable")}, BuildDirs: []string{at("src")}}

	// Check each path as a listed read path, device and build directory.
	for name, granted := range map[string]bool{
		"into": false, "relative": false, "chain": false, "source": false, "through": false,
		"parent/sub": false, "parent/missing": false, "out/sub": false, "out/missing": false, "writable/missing": false,
		"clear": true, "safe/sub": true, "missing": true, "clear/missing": true, "loop": true, "writable": true,
	} {
		path := at(name)
		listed := *p
		listed.ReadPaths, listed.Devices, listed.BuildDirs = []string{path}, []string{path}, []string{at("src"), path}
		for kind, err := range map[string]error{"read": listed.CheckRead(path), "device": listed.CheckDevice(path), "build": listed.CheckBuildDir(path)} {
			if (err == nil) != granted || err != nil && !errors.Is(err, ErrDenied) {
				t.Errorf("%s %s: err = %v, want granted = %v", kind, name, err, granted)
			}
		}
	}

	// The request still has to match the listed spelling.
	if err := p.CheckWrite(at("out")); !errors.Is(err, ErrDenied) {
		t.Errorf("write by the link's target: err = %v, want ErrDenied", err)
	}
	if err := p.CheckWrite(at("writable")); err != nil {
		t.Errorf("write by the listed link: %v", err)
	}
}

// TestPolicyCheckReadRepository grants a listed repository, and refuses one
// that jobs could redirect by writing any part of it.
func TestPolicyCheckReadRepository(t *testing.T) {
	// Lay out repositories beside a directory that jobs may write.
	root := t.TempDir()
	at := func(name string) string { return filepath.Join(root, name) }
	for _, dir := range []string{"repo", "holder/out", "out/repo", "linker"} {
		if err := os.MkdirAll(at(dir), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for name, target := range map[string]string{
		"link": at("out"),
		// The writable path lies in the repository and leads out of it.
		"linker/out": at("out"),
		"to-linker":  at("linker"),
	} {
		if err := os.Symlink(target, at(name)); err != nil {
			t.Fatal(err)
		}
	}
	p := &Policy{
		ReadPaths:  []string{at("repo"), at("holder"), at("out"), at("out/repo"), at("link"), at("linker"), at("to-linker")},
		WritePaths: []string{at("out"), at("holder/out"), at("linker/out"), at("unlisted")},
	}

	// Only the repository that no job can write is granted.
	for name, granted := range map[string]bool{
		"repo": true, "holder": false, "out": false, "out/repo": false, "link": false, "linker": false, "to-linker": false, "unlisted": false, "missing": false,
	} {
		err := p.CheckReadRepository(at(name))
		if (err == nil) != granted || err != nil && !errors.Is(err, ErrDenied) {
			t.Errorf("%s: err = %v, want granted = %v", name, err, granted)
		}
	}
	if err := (*Policy)(nil).CheckReadRepository(at("repo")); !errors.Is(err, ErrDenied) {
		t.Errorf("nil policy: err = %v, want ErrDenied", err)
	}
}
