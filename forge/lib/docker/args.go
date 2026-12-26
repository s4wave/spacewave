package forge_lib_docker

import (
	"crypto/sha256"
	"encoding/hex"
	"slices"
	"strconv"
	"strings"
)

// BuildDockerEnv renders the complete configured CLI environment as KEY=value arguments.
func BuildDockerEnv(conf *Config) []string {
	vals := conf.GetDockerEnv()
	env := make([]string, 0, len(vals))
	for _, key := range sortedMapKeys(vals) {
		env = append(env, key+"="+vals[key])
	}
	return env
}

// daemonEnvKeys are the environment variables that choose which Docker daemon,
// or which Podman container store, a CLI reaches. DOCKER_CONFIG and HOME locate
// the Docker CLI's current context, and HOME and XDG_RUNTIME_DIR locate
// Podman's store and rootless sockets.
var daemonEnvKeys = []string{"DOCKER_HOST", "DOCKER_CONTEXT", "DOCKER_CONFIG", "HOME", "XDG_RUNTIME_DIR"}

const daemonEnvDigestPrefix = "sha256:"

// daemonEnvDigest hashes a daemon-selecting environment variable so shared
// Space reservations compare daemon identity without exposing raw host paths
// or socket addresses.
func daemonEnvDigest(key, val string) string {
	sum := sha256.Sum256([]byte(key + "=" + val))
	return daemonEnvDigestPrefix + hex.EncodeToString(sum[:])
}

// BuildDaemonEnv renders digests of the variables that choose the daemon as
// KEY=sha256:<hex> entries, for a runtime's record to name its daemon without
// storing raw host paths in the shared Space.
//
// The entries don't name the context that docker context use selects in the
// configuration directory. An operator who switches it, or edits the context's
// endpoint, while containers run must switch it back for the Worker to stop
// them. Setting DOCKER_HOST or DOCKER_CONTEXT avoids this.
func BuildDaemonEnv(conf *Config) []string {
	env := make([]string, 0, len(daemonEnvKeys))
	for _, key := range daemonEnvKeys {
		env = append(env, key+"="+daemonEnvDigest(key, conf.GetDockerEnv()[key]))
	}
	return env
}

// ContainerUser is the numeric user, group and supplementary groups a
// container runs as.
type ContainerUser struct {
	// UID is the user ID.
	UID int
	// GID is the primary group ID.
	GID int
	// Groups are the supplementary group IDs.
	Groups []int
}

// buildCreateArgs renders the docker create invocation for the config.
// mounts follow the config's own bind mounts. A nil user keeps the image's
// user.
func buildCreateArgs(conf *Config, runtimeName string, mounts []*Mount, user *ContainerUser) []string {
	// Select the container creation command and reserved runtime name.
	args := []string{"create"}
	if runtimeName != "" {
		args = append(args, "--name", runtimeName)
	}

	// Enforce the same CPU and memory request that admission debits.
	cpu := strconv.FormatUint(conf.GetMilliCpu()/1000, 10)
	if fraction := conf.GetMilliCpu() % 1000; fraction != 0 {
		cpu += "." + strings.TrimRight(strconv.FormatUint(1000+fraction, 10)[1:], "0")
	}
	args = append(args, "--cpus", cpu, "--memory", strconv.FormatUint(conf.GetMemoryBytes(), 10))

	// Apply the explicitly requested network and host devices.
	if mode := conf.GetNetworkMode(); mode != "" {
		args = append(args, "--network", mode)
	}
	for _, device := range conf.GetDevices() {
		args = append(args, "--device", device)
	}
	if user != nil {
		args = append(args, "--user", strconv.Itoa(user.UID)+":"+strconv.Itoa(user.GID))
		for _, gid := range user.Groups {
			args = append(args, "--group-add", strconv.Itoa(gid))
		}
	}

	// Apply the container working directory, environment, and bind mounts.
	if workdir := conf.GetWorkdir(); workdir != "" {
		args = append(args, "--workdir", workdir)
	}
	for _, key := range sortedMapKeys(conf.GetEnv()) {
		args = append(args, "--env", key+"="+conf.GetEnv()[key])
	}
	for _, mount := range slices.Concat(conf.GetMounts(), mounts) {
		args = append(args, "--mount", buildMountArg(mount))
	}

	// Select the entrypoint, then end the options so Docker reads the image and
	// command as operands whatever they start with.
	entrypoint := conf.GetEntrypoint()
	if len(entrypoint) != 0 {
		args = append(args, "--entrypoint", entrypoint[0])
	}
	args = append(args, "--", conf.GetImage())
	if len(entrypoint) > 1 {
		args = append(args, entrypoint[1:]...)
	}
	args = append(args, conf.GetCommand()...)
	return args
}

// buildMountArg renders one bind mount in docker --mount syntax, with the
// options the Worker chooses before the paths.
func buildMountArg(mount *Mount) string {
	arg := "type=bind"
	if mount.GetReadOnly() {
		arg += ",readonly"
	}
	return arg + ",source=" + mount.GetHostPath() + ",target=" + mount.GetContainerPath()
}
