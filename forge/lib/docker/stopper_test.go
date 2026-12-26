package forge_lib_docker

import (
	"context"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	forge_hostaccess "github.com/s4wave/spacewave/forge/hostaccess"
	forge_runtime "github.com/s4wave/spacewave/forge/runtime"
)

// TestStopperUsesWorkerDockerCLI stops and removes a recorded container with
// the Worker's own Docker CLI, and runs nothing for a record that names
// another CLI, daemon or container.
func TestStopperUsesWorkerDockerCLI(t *testing.T) {
	// Stop the container through a runner that records the CLI it runs.
	runner := &recordingRunner{}
	stopper := NewStopper(runner, &forge_hostaccess.Policy{
		DockerPath: "docker-test", DockerEnv: map[string]string{"DOCKER_HOST": "unix:///test.sock"},
	})
	const name = "spacewave-f32de52f3890755fccd45c4e-2"
	reservation := func(rt *forge_runtime.BackendRuntimeIdentity) *forge_runtime.Reservation {
		return &forge_runtime.Reservation{
			ExecutionObjectKey: "exec/one", Generation: 2, Runtime: rt,
			State: forge_runtime.ReservationState_RESERVATION_STATE_PENDING_STOP,
		}
	}
	res := reservation(&forge_runtime.BackendRuntimeIdentity{
		Backend: "docker", Id: name, StopCommand: "docker-test",
		StopEnv: []string{"DOCKER_HOST=unix:///test.sock"}, StopTimeoutSeconds: 3,
	})
	stopped, err := stopper.StopRuntime(t.Context(), res)
	if err != nil {
		t.Fatal(err)
	}

	// Verify the stop result and the exact command and environment.
	if !stopped {
		t.Fatal("runtime stop not confirmed")
	}
	env := []string{"DOCKER_HOST=unix:///test.sock"}
	want := []recordedCommand{
		{name: "docker-test", args: []string{"stop", "--time", "3", name}, env: env},
		{name: "docker-test", args: []string{"rm", "--force", name}, env: env},
	}
	if !reflect.DeepEqual(runner.commands, want) {
		t.Fatalf("stop commands = %+v, want %+v", runner.commands, want)
	}

	// Stop the container of an expired lease, whose generation has moved on.
	runner.commands = nil
	res.Generation = 3
	res.Cleanup = &forge_runtime.CleanupReceipt{Reason: forge_runtime.CleanupReason_CLEANUP_REASON_EXPIRED}
	if stopped, err := stopper.StopRuntime(t.Context(), res); err != nil || !stopped {
		t.Fatalf("expired: stopped=%v err=%v", stopped, err)
	}
	if !reflect.DeepEqual(runner.commands, want) {
		t.Fatalf("expired stop commands = %+v, want %+v", runner.commands, want)
	}

	// Refuse records this Worker's CLI does not reach, and every container but
	// the one it names for the reservation and generation.
	runner.commands = nil
	other := ContainerName(forge_runtime.BuildReservationObjectKey("exec/two"), 2)
	for name, rt := range map[string]*forge_runtime.BackendRuntimeIdentity{
		"backend":     {Backend: "other", Id: name, StopCommand: "docker-test", StopEnv: env},
		"command":     {Backend: "docker", Id: name, StopCommand: "/tmp/docker", StopEnv: env},
		"daemon":      {Backend: "docker", Id: name, StopCommand: "docker-test", StopEnv: []string{"DOCKER_HOST=tcp://elsewhere:2375"}},
		"option":      {Backend: "docker", Id: "--all", StopCommand: "docker-test", StopEnv: env},
		"container":   {Backend: "docker", Id: "database", StopCommand: "docker-test", StopEnv: env},
		"reservation": {Backend: "docker", Id: other, StopCommand: "docker-test", StopEnv: env},
		"generation":  {Backend: "docker", Id: strings.TrimSuffix(name, "2") + "1", StopCommand: "docker-test", StopEnv: env},
	} {
		if stopped, err := stopper.StopRuntime(t.Context(), reservation(rt)); !errors.Is(err, forge_runtime.ErrStopDenied) || stopped {
			t.Errorf("%s: stopped=%v err=%v, want ErrStopDenied", name, stopped, err)
		}
	}
	if len(runner.commands) != 0 {
		t.Fatalf("refused records ran %+v", runner.commands)
	}
}

// TestStopperComparesWholeDaemonIdentity refuses a container started with
// another value of any variable that chooses the daemon, also one that was
// unset, and stops one whose older record leaves variables out.
func TestStopperComparesWholeDaemonIdentity(t *testing.T) {
	// Record a container launched with some variables set and some unset.
	launch := map[string]string{"HOME": "/home/worker", "DOCKER_CONFIG": "/etc/worker", "PATH": "/bin"}
	record := BuildDaemonEnv(&Config{DockerEnv: launch})
	want := []string{
		"DOCKER_HOST=" + daemonEnvDigest("DOCKER_HOST", ""),
		"DOCKER_CONTEXT=" + daemonEnvDigest("DOCKER_CONTEXT", ""),
		"DOCKER_CONFIG=" + daemonEnvDigest("DOCKER_CONFIG", "/etc/worker"),
		"HOME=" + daemonEnvDigest("HOME", "/home/worker"),
		"XDG_RUNTIME_DIR=" + daemonEnvDigest("XDG_RUNTIME_DIR", ""),
	}
	if !reflect.DeepEqual(record, want) {
		t.Fatalf("record = %q, want %q", record, want)
	}
	for _, entry := range record {
		if strings.Contains(entry, "/home/worker") || strings.Contains(entry, "/etc/worker") {
			t.Fatalf("BuildDaemonEnv leaked raw host value in %q", entry)
		}
	}

	// stop asks a Worker with env to stop the container recorded as stopEnv.
	stop := func(env map[string]string, stopEnv []string) (bool, []recordedCommand, error) {
		runner := &recordingRunner{}
		stopped, err := NewStopper(runner, &forge_hostaccess.Policy{DockerEnv: env}).StopRuntime(t.Context(), &forge_runtime.Reservation{
			ExecutionObjectKey: "exec/one", Generation: 1,
			State: forge_runtime.ReservationState_RESERVATION_STATE_PENDING_STOP,
			Runtime: &forge_runtime.BackendRuntimeIdentity{
				Backend: "docker", StopCommand: "docker", StopEnv: stopEnv,
				Id: ContainerName(forge_runtime.BuildReservationObjectKey("exec/one"), 1),
			},
		})
		return stopped, runner.commands, err
	}

	// The same environment stops it. PATH does not choose the daemon.
	same := maps.Clone(launch)
	same["PATH"] = "/usr/bin"
	if stopped, _, err := stop(same, record); err != nil || !stopped {
		t.Fatalf("same daemon: stopped=%v err=%v", stopped, err)
	}

	// A change of any one variable refuses it. A record that lacks the variable,
	// as an older one does, is refused only for a host or a context.
	for i, key := range daemonEnvKeys {
		changed := maps.Clone(launch)
		changed[key] = "/elsewhere"
		if stopped, commands, err := stop(changed, record); !errors.Is(err, forge_runtime.ErrStopDenied) || stopped || len(commands) != 0 {
			t.Errorf("changed %s: stopped=%v commands=%v err=%v, want ErrStopDenied", key, stopped, commands, err)
		}
		wantStopped := key != "DOCKER_HOST" && key != "DOCKER_CONTEXT"
		stopped, _, err := stop(changed, slices.Delete(slices.Clone(record), i, i+1))
		if stopped != wantStopped || errors.Is(err, forge_runtime.ErrStopDenied) == wantStopped {
			t.Errorf("older record without %s: stopped=%v err=%v", key, stopped, err)
		}
	}
}

// TestSameCommandResolvesPath counts a command and the path it resolves to as
// the same, and other executables as different.
func TestSameCommandResolvesPath(t *testing.T) {
	// Put one CLI in PATH and another of the same name outside it.
	dir, other := t.TempDir(), t.TempDir()
	for _, d := range []string{dir, other} {
		if err := os.WriteFile(filepath.Join(d, "docker-test"), []byte("#!/bin/sh\n"), 0o700); err != nil { //nolint:gosec // the test CLI must be executable
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir)

	// Compare each with the bare name.
	for command, want := range map[string]bool{
		"docker-test":                       true,
		filepath.Join(dir, "docker-test"):   true,
		filepath.Join(other, "docker-test"): false,
		"/missing/docker-test":              false,
	} {
		if got := sameCommand(command, "docker-test"); got != want {
			t.Errorf("sameCommand(%q) = %v, want %v", command, got, want)
		}
	}
}

// TestStopperRemovesSlowContainerInTime removes a container that ignores the
// stop signal before the caller's deadline, whatever timeout its job chose.
func TestStopperRemovesSlowContainerInTime(t *testing.T) {
	for _, tt := range []struct {
		name string
		// saved is the timeout that the job chose, in seconds.
		saved uint32
		// deadline is the time the caller allows, or zero for no deadline.
		deadline time.Duration
		// grace is the time that docker stop is given, in seconds.
		grace string
	}{
		{name: "renewal", saved: 3600, deadline: 20 * time.Second, grace: "15"},
		{name: "renewal without a saved timeout", deadline: 20 * time.Second, grace: "10"},
		{name: "little time left", saved: 45, deadline: 4 * time.Second, grace: "1"},
		{name: "startup", saved: 3600, grace: "60"},
		{name: "startup with a short timeout", saved: 45, grace: "45"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				// Allow the caller's time.
				ctx := t.Context()
				if tt.deadline != 0 {
					var cancel context.CancelFunc
					ctx, cancel = context.WithTimeout(ctx, tt.deadline)
					defer cancel()
				}

				// Stop a container that never exits by itself.
				runner := &recordingRunner{stopHangs: true}
				name := ContainerName(forge_runtime.BuildReservationObjectKey("exec/one"), 1)
				stopped, err := NewStopper(runner, &forge_hostaccess.Policy{}).StopRuntime(ctx, &forge_runtime.Reservation{
					ExecutionObjectKey: "exec/one", Generation: 1,
					State:   forge_runtime.ReservationState_RESERVATION_STATE_PENDING_STOP,
					Runtime: &forge_runtime.BackendRuntimeIdentity{Backend: "docker", Id: name, StopTimeoutSeconds: tt.saved},
				})
				if err != nil || !stopped {
					t.Fatalf("stopped=%v err=%v", stopped, err)
				}

				// The removal ran with time left to record it.
				if err := ctx.Err(); err != nil {
					t.Fatalf("the caller's time ran out: %v", err)
				}
				if len(runner.commands) != 2 || !slices.Equal(runner.commands[0].args, []string{"stop", "--time", tt.grace, name}) || runner.commands[1].args[0] != "rm" {
					t.Fatalf("commands = %+v, want a stop within %s s and a removal", runner.commands, tt.grace)
				}
			})
		})
	}
}
