package forge_lib_docker

import (
	"maps"
	"strings"

	"github.com/pkg/errors"
	forge_hostaccess "github.com/s4wave/spacewave/forge/hostaccess"
)

// resolveHostAccess returns conf with the Worker's Docker CLI and environment.
// It refuses a job that names others, or a bind mount, device or network host
// does not grant.
func resolveHostAccess(conf *Config, host *forge_hostaccess.Policy) (*Config, error) {
	// Refuse host access the Worker does not grant.
	if err := host.CheckDockerCLI(conf.GetDockerPath(), conf.GetDockerEnv()); err != nil {
		return nil, err
	}
	for _, mount := range conf.GetMounts() {
		check := host.CheckWrite
		if mount.GetReadOnly() {
			check = host.CheckRead
		}
		if err := check(mount.GetHostPath()); err != nil {
			return nil, errors.Wrap(err, "mounts")
		}
	}
	for _, device := range conf.GetDevices() {
		node, _, _ := strings.Cut(device, ":")
		if err := host.CheckDevice(node); err != nil {
			return nil, errors.Wrap(err, "devices")
		}
	}
	if err := host.CheckNetwork(conf.GetNetworkMode()); err != nil {
		return nil, errors.Wrap(err, "network_mode")
	}

	// Run the Worker's own Docker CLI against the Worker's own daemon.
	conf = conf.CloneVT()
	conf.DockerPath, conf.DockerEnv = host.GetDockerPath(), maps.Clone(host.GetDockerEnv())
	return conf, nil
}
