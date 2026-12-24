package forge_lib_docker

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	forge_hostaccess "github.com/s4wave/spacewave/forge/hostaccess"
	s4wave_device "github.com/s4wave/spacewave/sdk/device"
)

// TestBuildCreateArgsPinsEnvMountsWorkdirImageCommand preserves explicit container options.
func TestBuildCreateArgsPinsEnvMountsWorkdirImageCommand(t *testing.T) {
	// Seed a host environment value that must not reach Docker.
	t.Setenv("FORGE_DOCKER_SENTINEL", "host-secret")

	// Configure explicit container options for the Docker create command.
	conf := &Config{
		Image:       "ghbot:dev",
		NetworkMode: "host",
		Devices:     []string{"/dev/kvm:/dev/kvm:rw"},
		Workdir:     "/work/repo",
		MilliCpu:    1500,
		MemoryBytes: 1 << 30,
		Env: map[string]string{
			"BETA":  "two",
			"ALPHA": "one",
		},
		Mounts: []*Mount{
			{HostPath: "/host/socket", ContainerPath: "/run/ghbot.sock"},
			{HostPath: "/host/work", ContainerPath: "/work/repo", ReadOnly: true},
		},
		Command:    []string{"-h"},
		Entrypoint: []string{"ghbot-agent", "--quiet"},
	}

	// Compare the Docker create arguments with their explicit configuration.
	got := buildCreateArgs(conf, "", nil, &ContainerUser{UID: 1000, GID: 1000, Groups: []int{993}})
	want := []string{
		"create",
		"--cpus", "1.5", "--memory", "1073741824",
		"--network", "host",
		"--device", "/dev/kvm:/dev/kvm:rw",
		"--user", "1000:1000", "--group-add", "993",
		"--workdir", "/work/repo",
		"--env", "ALPHA=one",
		"--env", "BETA=two",
		"--mount", "type=bind,source=/host/socket,target=/run/ghbot.sock",
		"--mount", "type=bind,readonly,source=/host/work,target=/work/repo",
		"--entrypoint", "ghbot-agent",
		"--", "ghbot:dev",
		"--quiet", "-h",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("create args mismatch\nwant: %#v\n got: %#v", want, got)
	}
	for _, arg := range got {
		if arg == "FORGE_DOCKER_SENTINEL=host-secret" {
			t.Fatal("host environment leaked into container env args")
		}
	}
}

// TestBuildDockerEnvIsExplicit excludes the host environment from Docker commands.
func TestBuildDockerEnvIsExplicit(t *testing.T) {
	// Seed a host environment value that must not reach Docker.
	t.Setenv("FORGE_DOCKER_SENTINEL", "host-secret")

	// Require Docker CLI environment to contain only configured entries.
	got := BuildDockerEnv(&Config{
		DockerEnv: map[string]string{
			"DOCKER_HOST": "unix:///var/run/docker.sock",
		},
	})
	want := []string{"DOCKER_HOST=unix:///var/run/docker.sock"}
	if !slices.Equal(got, want) {
		t.Fatalf("docker env mismatch\nwant: %#v\n got: %#v", want, got)
	}
	if slices.Contains(got, "FORGE_DOCKER_SENTINEL=host-secret") {
		t.Fatal("host environment leaked into docker CLI env")
	}
}

// TestExecuteRejectsMissingRequestBeforeCreate keeps the Docker effect behind
// the target's explicit capacity declaration.
func TestExecuteRejectsMissingRequestBeforeCreate(t *testing.T) {
	for name, conf := range map[string]*Config{
		"missing request": {Image: "img"},
		"dash image":      {Image: "--read-only", Command: []string{"img"}, MilliCpu: 1000, MemoryBytes: 1 << 20},
		"card node in devices": {
			Image: "img", MilliCpu: 1000, MemoryBytes: 1 << 20,
			Devices: []string{"/dev/kfd:/dev/kfd:rw"},
		},
	} {
		// Configure an offline Docker runner and execution admission grant.
		runner := &recordingRunner{}
		ctrl := NewController(nil, nil, conf, &recordingAdmission{name: "unused"}, nil)
		ctrl.runner = runner
		ctrl.handle = noopExecHandle{}

		// Reject execution before any Docker effect.
		if err := ctrl.Execute(t.Context()); err == nil {
			t.Fatalf("%s: config was accepted", name)
		}
		if len(runner.commands) != 0 {
			t.Fatalf("%s: Docker commands ran before validation: %+v", name, runner.commands)
		}
	}
}

// TestValidateRefusesMountValuesDockerWouldSplit refuses each value of a
// --mount option that Docker's CSV reader would not read back as written.
func TestValidateRefusesMountValuesDockerWouldSplit(t *testing.T) {
	for name, set := range map[string]func(c *Config, val string){
		"host path":      func(c *Config, val string) { c.Mounts = []*Mount{{HostPath: "/a" + val, ContainerPath: "/a"}} },
		"container path": func(c *Config, val string) { c.Mounts = []*Mount{{HostPath: "/a", ContainerPath: "/a" + val}} },
		"input name":     func(c *Config, val string) { c.InputMounts = map[string]string{"a" + val: "/a"} },
		"input path":     func(c *Config, val string) { c.InputMounts = map[string]string{"a": "/a" + val} },
		"output dir":     func(c *Config, val string) { c.OutputDir = "/a" + val },
	} {
		// An ordinary value passes, and each special character is refused.
		for _, val := range []string{" b", ",b", "\"b", "\nb", "\rb", "\x00b"} {
			conf := &Config{Image: "img", MilliCpu: 1000, MemoryBytes: 1 << 20}
			set(conf, val)
			if err := conf.Validate(); (err == nil) != (val == " b") {
				t.Errorf("%s with %q: err = %v", name, val, err)
			}
		}
	}
}

// TestValidateImageRequiresRegistryReference accepts registry references and
// refuses image names that Podman loads from the host.
func TestValidateImageRequiresRegistryReference(t *testing.T) {
	// Registry references pass, with a port, tag or digest.
	digest := "@sha256:" + strings.Repeat("0a", 32)
	for _, image := range []string{
		"img", "ghbot:dev", "docker:dind", "debian" + digest, "localhost/a:b",
		"localhost:5000/a/b__c:tag", "registry.example.com:5000/a-b/c.d:v1" + digest,
		"[::1]:5000/a", "sha256:" + strings.Repeat("0a", 32),
	} {
		if err := validateImage(image); err != nil {
			t.Errorf("%s: %v", image, err)
		}
	}

	// Transports, host paths and malformed references are refused.
	for _, image := range []string{
		"", "--read-only", "docker-archive:/x", "docker-archive:x", "oci-archive:/x.tar", "oci:x", "oci:/x:tag",
		"dir:/x", "dir:x", "containers-storage:x", "docker-daemon:x:latest", "sif:x", "sif:5000/x", "ostree:x",
		"tarball:x", "atomic:x", "docker://x", "/x", "./x", "../x", "a//b", "Upper", "a b", "a\n", "a:", "a@sha256:00",
		strings.Repeat("a", maxImageNameLen+1),
	} {
		if err := validateImage(image); err == nil {
			t.Errorf("%q: image was accepted", image)
		}
	}
}

// TestExecuteRefusesUngrantedHostAccess runs no Docker command for a job that
// asks a Worker without grants for host access.
func TestExecuteRefusesUngrantedHostAccess(t *testing.T) {
	for name, ask := range map[string]func(*Config){
		"docker path": func(c *Config) { c.DockerPath = "/tmp/docker" },
		"docker env":  func(c *Config) { c.DockerEnv = map[string]string{"DOCKER_HOST": "tcp://elsewhere:2375"} },
		"mount":       func(c *Config) { c.Mounts = []*Mount{{HostPath: "/etc", ContainerPath: "/etc", ReadOnly: true}} },
		"device":      func(c *Config) { c.Devices = []string{"/dev/kvm:/dev/kvm:rw"} },
		"network":     func(c *Config) { c.NetworkMode = "host" },
	} {
		// Ask for one kind of host access.
		conf := &Config{Image: "img", MilliCpu: 1000, MemoryBytes: 1 << 20}
		ask(conf)
		runner := &recordingRunner{}
		ctrl := NewController(nil, nil, conf, &recordingAdmission{name: "unused"}, nil)
		ctrl.runner = runner
		ctrl.handle = noopExecHandle{}

		// The controller refuses it before any Docker effect.
		if err := ctrl.Execute(t.Context()); !errors.Is(err, forge_hostaccess.ErrDenied) {
			t.Errorf("%s: err = %v, want ErrDenied", name, err)
		}
		if len(runner.commands) != 0 {
			t.Errorf("%s: Docker commands ran: %+v", name, runner.commands)
		}
	}
}

// TestExecuteRunsCreateStartWait retains admitted Docker output after a successful run.
func TestExecuteRunsCreateStartWait(t *testing.T) {
	// Configure an offline Docker runner and execution admission grant.
	runner := &recordingRunner{
		outputs: map[string][]byte{
			"create": []byte("container-123\n"),
			"start":  []byte("container-123\n"),
			"wait":   []byte("0\n"),
			"logs":   []byte("build complete\n"),
		},
		stderr: []byte("warning\n"),
	}
	admission := &recordingAdmission{name: "test-runtime", devices: []string{"/dev/kfd", "/dev/dri/renderD128"}}
	ctrl := NewController(nil, nil, &Config{
		Cards:       &s4wave_device.GraphicsCardRequest{Count: 1},
		DockerPath:  "docker-test",
		DockerEnv:   map[string]string{"DOCKER_HOST": "unix:///var/run/docker.sock"},
		Image:       "ghbot:dev",
		NetworkMode: "host",
		Devices:     []string{"/dev/kvm:/dev/kvm:rw"},
		MilliCpu:    1000,
		MemoryBytes: 1 << 20,
		Workdir:     "/work/repo",
		Env:         map[string]string{"GHBOT_SOCKET": "/run/ghbot.sock"},
		Mounts: []*Mount{
			{HostPath: "/host/socket", ContainerPath: "/run/ghbot.sock"},
		},
		Command: []string{"ghbot-agent", "-h"},
	}, admission, &forge_hostaccess.Policy{
		DockerPath: "docker-test",
		DockerEnv:  map[string]string{"DOCKER_HOST": "unix:///var/run/docker.sock"},
		WritePaths: []string{"/host/socket"},
		Devices:    []string{"/dev/kvm"},
		Networks:   []string{"host"},
	})
	ctrl.runner = runner
	handle := &recordingExecHandle{}
	ctrl.handle = handle

	// Execute the admitted Docker commands and inspect their retained output.
	if err := ctrl.Execute(t.Context()); err != nil {
		t.Fatal(err.Error())
	}
	if admission.executionKey != "exec/test" || admission.request.GetMilliCpu() != 1000 || admission.request.GetMemoryBytes() != 1<<20 ||
		admission.request.GetCards().GetCount() != 1 {
		t.Fatalf("Docker request did not reach admission: key=%q request=%+v", admission.executionKey, admission.request)
	}

	// Compare the complete Docker command sequence with the admitted runtime name.
	want := []recordedCommand{
		{
			name: "docker-test",
			args: []string{
				"create", "--name", "test-runtime", "--cpus", "1", "--memory", "1048576",
				"--network", "host",
				"--device", "/dev/kvm:/dev/kvm:rw",
				"--device", "/dev/kfd",
				"--device", "/dev/dri/renderD128",
				"--workdir", "/work/repo",
				"--env", "GHBOT_SOCKET=/run/ghbot.sock",
				"--mount", "type=bind,source=/host/socket,target=/run/ghbot.sock",
				"--", "ghbot:dev",
				"ghbot-agent", "-h",
			},
			env: []string{"DOCKER_HOST=unix:///var/run/docker.sock"},
		},
		{name: "docker-test", args: []string{"start", "container-123"}, env: []string{"DOCKER_HOST=unix:///var/run/docker.sock"}},
		{name: "docker-test", args: []string{"wait", "container-123"}, env: []string{"DOCKER_HOST=unix:///var/run/docker.sock"}},
		{name: "docker-test", args: []string{"logs", "container-123"}, env: []string{"DOCKER_HOST=unix:///var/run/docker.sock"}},
	}
	if !reflect.DeepEqual(runner.commands, want) {
		t.Fatalf("commands mismatch\nwant: %#v\n got: %#v", want, runner.commands)
	}
	if !reflect.DeepEqual(handle.logs, []recordedLog{{"info", "build complete\n"}, {"error", "warning\n"}}) {
		t.Fatalf("retained output mismatch: %#v", handle.logs)
	}
}

// TestExecuteReservesAgainWhenDrainFencesLaunch keeps a drain that races the
// launch from failing the Execution: the voided reservation is released and
// the controller reserves again.
func TestExecuteReservesAgainWhenDrainFencesLaunch(t *testing.T) {
	// Fence the first launch as a drain would.
	runner := &recordingRunner{
		outputs: map[string][]byte{
			"create": []byte("container-123\n"),
			"start":  []byte("container-123\n"),
			"wait":   []byte("0\n"),
			"logs":   nil,
		},
	}
	admission := &recordingAdmission{name: "test-runtime", drainedLaunches: 1}
	ctrl := NewController(nil, nil, &Config{Image: "img", MilliCpu: 1000, MemoryBytes: 1 << 20}, admission, nil)
	ctrl.runner = runner
	ctrl.handle = &recordingExecHandle{}

	// The Execution completes under the second reservation.
	if err := ctrl.Execute(t.Context()); err != nil {
		t.Fatal(err)
	}
	if admission.reserves != 2 || admission.releases != 2 {
		t.Fatalf("reserves=%d releases=%d, want 2 and 2", admission.reserves, admission.releases)
	}
}

// TestExecuteRetainsOutputOnFailure verifies failed command output survives in
// the Execution log along with its nonzero result.
func TestExecuteRetainsOutputOnFailure(t *testing.T) {
	// Configure an offline Docker runner and execution admission grant.
	runner := &recordingRunner{outputs: map[string][]byte{
		"create": []byte("container-123\n"),
		"wait":   []byte("2\n"),
		"logs":   []byte("compile failed\n"),
	}, stderr: []byte("missing package\n")}
	ctrl := NewController(nil, nil, &Config{Image: "go:latest", MilliCpu: 1000, MemoryBytes: 1 << 20}, &recordingAdmission{name: "test-runtime"}, nil)
	ctrl.runner = runner
	handle := &recordingExecHandle{}
	ctrl.handle = handle

	// Preserve logs when the Docker container exits with a failure.
	err := ctrl.Execute(t.Context())
	if err == nil || err.Error() != "docker container exited with status 2" {
		t.Fatalf("unexpected exit result: %v", err)
	}
	if !reflect.DeepEqual(handle.logs, []recordedLog{{"info", "compile failed\n"}, {"error", "missing package\n"}}) {
		t.Fatalf("failed command output missing: %#v", handle.logs)
	}
}

// TestExecuteLaunchFailuresReleaseNamedGrant checks that Docker create and
// start errors still surrender the preactivated named runtime grant.
func TestExecuteLaunchFailuresReleaseNamedGrant(t *testing.T) {
	for _, stage := range []string{"create", "start"} {
		t.Run(stage, func(t *testing.T) {
			// Configure an offline Docker runner and execution admission grant.
			runner := &recordingRunner{
				outputs: map[string][]byte{"create": []byte("container-123\n")},
				errors:  map[string]error{stage: context.Canceled},
			}
			released := 0
			grant := &recordingAdmission{name: "named-runtime", release: func(context.Context) error {
				released++
				return nil
			}}
			ctrl := NewController(nil, nil, &Config{Image: "img", MilliCpu: 1000, MemoryBytes: 1 << 20}, grant, nil)
			ctrl.runner = runner
			ctrl.handle = noopExecHandle{}

			// Execute the failed Docker launch and inspect release of its named grant.
			if err := ctrl.Execute(t.Context()); err == nil {
				t.Fatal("failed Docker launch returned no error")
			}
			if released != 1 {
				t.Fatalf("grant released %d times, want once", released)
			}
			if len(runner.commands) == 0 || !slices.Contains(runner.commands[0].args, "named-runtime") {
				t.Fatalf("Docker create lost runtime name: %+v", runner.commands)
			}
		})
	}
}

// TestExecuteStopsContainerOnCancel releases the runtime grant after cancellation.
func TestExecuteStopsContainerOnCancel(t *testing.T) {
	// Give the offline runner a cancellation gate at container wait.
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)

	// Configure an offline Docker runner and execution admission grant.
	runner := &recordingRunner{
		outputs: map[string][]byte{
			"create": []byte("container-123\n"),
			"start":  []byte("container-123\n"),
			"stop":   []byte("container-123\n"),
		},
		waitStarted: make(chan struct{}),
		waitCancel:  cancel,
	}
	ctrl := NewController(nil, nil, &Config{
		DockerPath:         "docker-test",
		Image:              "ghbot:dev",
		StopTimeoutSeconds: 3,
		MilliCpu:           1000,
		MemoryBytes:        1 << 20,
	}, &recordingAdmission{name: "test-runtime", release: func(ctx context.Context) error {
		_, err := runner.Run(ctx, "docker-test", []string{"stop", "--time", "3", "test-runtime"}, []string{})
		return err
	}}, &forge_hostaccess.Policy{DockerPath: "docker-test"})
	ctrl.runner = runner
	ctrl.handle = noopExecHandle{}

	// Join the Docker execution after the runner signals cancellation.
	errCh := make(chan error, 1)
	go func() {
		errCh <- ctrl.Execute(ctx)
	}()

	// Observe the runner's wait gate and join cancellation.
	<-runner.waitStarted
	if err := <-errCh; err != context.Canceled {
		t.Fatalf("expected context.Canceled, got %v", err)
	}

	// Require release of the named Docker runtime with its configured stop timeout.
	wantStop := recordedCommand{
		name: "docker-test",
		args: []string{"stop", "--time", "3", "test-runtime"},
		env:  []string{},
	}
	if !slices.ContainsFunc(runner.commands, func(cmd recordedCommand) bool {
		return reflect.DeepEqual(cmd, wantStop)
	}) {
		t.Fatalf("missing stop command in %#v", runner.commands)
	}
}
