package forge_lib_docker

import (
	"context"
	"os/exec"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/pkg/errors"
	forge_hostaccess "github.com/s4wave/spacewave/forge/hostaccess"
	forge_runtime "github.com/s4wave/spacewave/forge/runtime"
)

const (
	// defaultStopGrace is the time docker stop gives a container without a
	// saved timeout before it kills it.
	defaultStopGrace = 10 * time.Second
	// maxStopGrace caps the saved timeout. The job chooses it, and the Worker
	// takes no new work until its earlier runtimes have stopped.
	maxStopGrace = time.Minute
	// stopReserve is the part of the caller's deadline kept for the forced
	// removal and for the caller to record the stop.
	stopReserve = 5 * time.Second
	// stopOverrun is the time past the grace period that docker stop gets to
	// kill the container and return.
	stopOverrun = 2 * time.Second
)

// Stopper stops Docker runtimes with the Worker's own Docker CLI.
type Stopper struct {
	// runner executes the CLI.
	runner DockerRunner
	// host selects the Worker's CLI and its environment.
	host *forge_hostaccess.Policy
}

// NewStopper constructs an idempotent Docker runtime stopper that runs the CLI
// host selects.
func NewStopper(runner DockerRunner, host *forge_hostaccess.Policy) *Stopper {
	return &Stopper{runner: runner, host: host}
}

// ContainerName returns the name of the container that runs one generation of a
// reservation. The Worker creates and stops the container by this name.
func ContainerName(reservationObjectKey string, generation uint64) string {
	return "spacewave-" + path.Base(reservationObjectKey) + "-" + strconv.FormatUint(generation, 10)
}

// checkIdentity refuses a runtime recorded under another name than its
// reservation's container, or under another CLI or daemon than the Worker's.
// The record is in the Space, so the Worker neither stops any container nor
// runs any command it names, and the Worker's own CLI would report the
// container gone while it still runs elsewhere. Each refusal is an
// ErrStopDenied.
func (s *Stopper) checkIdentity(res *forge_runtime.Reservation) error {
	// Compare the recorded name.
	rt := res.GetRuntime()
	if own := ContainerName(res.ObjectKey(), res.LaunchGeneration()); rt.GetId() != own {
		return errors.Wrapf(forge_runtime.ErrStopDenied, "runtime %q is not the reservation's container %s", rt.GetId(), own)
	}

	// Compare the recorded CLI. An older record may leave the default out.
	if rt.StopCommand != "" && !sameCommand(rt.StopCommand, s.host.GetDockerPath()) {
		return errors.Wrapf(forge_runtime.ErrStopDenied, "runtime %s uses the Docker CLI %q, not this Worker's %q", rt.Id, rt.StopCommand, s.host.GetDockerPath())
	}

	// Compare the recorded daemon, by the variables the record holds. An older
	// record that holds any was launched with only those, so it went to the
	// default daemon unless it names a host or a context.
	recorded := make(map[string]string, len(rt.StopEnv))
	for _, entry := range rt.StopEnv {
		key, val, _ := strings.Cut(entry, "=")
		recorded[key] = val
	}
	if len(recorded) != 0 {
		for _, key := range []string{"DOCKER_HOST", "DOCKER_CONTEXT"} {
			if _, ok := recorded[key]; !ok {
				recorded[key] = ""
			}
		}
	}
	for _, key := range daemonEnvKeys {
		val, ok := recorded[key]
		if !ok {
			continue
		}
		own := s.host.GetDockerEnv()[key]
		if strings.HasPrefix(val, daemonEnvDigestPrefix) {
			if val != daemonEnvDigest(key, own) {
				return errors.Wrapf(forge_runtime.ErrStopDenied, "runtime %s uses a different %s than this Worker", rt.Id, key)
			}
			continue
		}
		if val != own {
			return errors.Wrapf(forge_runtime.ErrStopDenied, "runtime %s uses a different %s than this Worker", rt.Id, key)
		}
	}
	return nil
}

// sameCommand reports whether a and b name the same executable, either as
// written or once both are looked up in this process's PATH, as docker and
// /usr/bin/docker may.
func sameCommand(a, b string) bool {
	return a == b || commandPath(a) == commandPath(b)
}

// commandPath returns the absolute path that command runs, or command itself
// when it is not found.
func commandPath(command string) string {
	found, err := exec.LookPath(command)
	if err != nil {
		return command
	}
	if abs, err := filepath.Abs(found); err == nil {
		return abs
	}
	return found
}

// stopGrace returns how long the container of rt may take to exit. That is its
// saved timeout up to maxStopGrace, cut short when ctx ends sooner, and at
// least a second. A caller with a deadline thus always reaches the forced
// removal, however long the container ignores the signal.
func stopGrace(ctx context.Context, rt *forge_runtime.BackendRuntimeIdentity) time.Duration {
	grace := defaultStopGrace
	if secs := rt.GetStopTimeoutSeconds(); secs != 0 {
		grace = min(time.Duration(secs)*time.Second, maxStopGrace)
	}
	if deadline, ok := ctx.Deadline(); ok {
		grace = min(grace, time.Until(deadline)-stopReserve)
	}
	return max(grace.Truncate(time.Second), time.Second)
}

// StopRuntime stops the reservation's Docker container within its grace period
// and removes it, confirming once the container is gone. Every Docker runtime
// ends here: its reservation's release after the Execution has read the exit
// status and logs, a cancel or drain, and the next Worker's reconcile after a
// crash left it running. Nothing reads the container after that, so removing
// it keeps finished runs from piling up on the host. A container that stays
// after a failed removal leaves the stop pending, to be retried.
func (s *Stopper) StopRuntime(ctx context.Context, res *forge_runtime.Reservation) (bool, error) {
	// Require a Docker runtime that this Worker's CLI reaches.
	rt := res.GetRuntime()
	if rt.GetBackend() != "docker" {
		return false, errors.Wrapf(forge_runtime.ErrStopDenied, "unsupported runtime backend %q", rt.GetBackend())
	}
	if err := s.checkIdentity(res); err != nil {
		return false, err
	}

	// Stop the container within its grace period, then remove it, which also
	// ends one the stop could not.
	command, env := s.host.GetDockerPath(), BuildDockerEnv(&Config{DockerEnv: s.host.GetDockerEnv()})
	grace := stopGrace(ctx, rt)
	stopCtx, cancel := context.WithTimeout(ctx, grace+stopOverrun)
	_, stopErr := s.runner.Run(stopCtx, command, []string{"stop", "--time", strconv.Itoa(int(grace / time.Second)), rt.Id}, env)
	cancel()
	_, rmErr := s.runner.Run(ctx, command, []string{"rm", "--force", rt.Id}, env)
	if rmErr == nil {
		return true, nil
	}

	// A failed removal may name a container already gone; list it to see.
	out, listErr := s.runner.Run(ctx, command, []string{"ps", "-a", "--filter", "name=^/" + rt.Id + "$", "--format", "{{.ID}}"}, env)
	if listErr == nil && strings.TrimSpace(string(out)) == "" {
		return true, nil
	}
	if stopErr != nil {
		return false, stopErr
	}
	return false, rmErr
}

// _ is a type assertion.
var _ forge_runtime.RuntimeStopper = (*Stopper)(nil)
