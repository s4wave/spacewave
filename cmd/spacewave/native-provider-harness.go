//go:build native_provider_harness && !js

package main

import (
	"context"
	"math"
	"net"
	"net/url"
	"os"
	"strconv"
	"strings"

	aperture_cli "github.com/aperturerobotics/cli"
	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/controller/configset"
	configset_proto "github.com/aperturerobotics/controllerbus/controller/configset/proto"
	"github.com/pkg/errors"
	cli_entrypoint "github.com/s4wave/spacewave/bldr/cli/entrypoint"
	provider "github.com/s4wave/spacewave/core/provider"
	provider_local "github.com/s4wave/spacewave/core/provider/local"
	provider_spacewave "github.com/s4wave/spacewave/core/provider/spacewave"
	"github.com/sirupsen/logrus"
)

// nativeProviderHarnessEndpointEnvKey names the variable that points an
// isolated native provider test build at its loopback cloud fixture. The
// fixture picks its port at runtime, so the endpoint is read when the bus
// starts rather than fixed at link time. Production builds exclude this file.
const nativeProviderHarnessEndpointEnvKey = "SPACEWAVE_NATIVE_PROVIDER_HARNESS_ENDPOINT"

// nativeProviderHarnessEndpoint returns the fixture endpoint, or "" when the
// harness build runs without one.
func nativeProviderHarnessEndpoint() string {
	return os.Getenv(nativeProviderHarnessEndpointEnvKey)
}

type nativeProviderHarnessEnvValue struct {
	value string
	set   bool
}

var nativeProviderHarnessEndpointEnv = []string{
	"SPACEWAVE_CLOUD_BASE_URL",
	"SPACEWAVE_CLOUD_ACCOUNT_BASE_URL",
	"SPACEWAVE_CLOUD_PUBLIC_BASE_URL",
	"SPACEWAVE_CLOUD_SIGNING_ENV_PREFIX",
}

func init() {
	configSets = append(configSets, nativeProviderHarnessConfigSet)
	cliCommands = append(cliCommands, newNativeProviderHarnessCommand)
}

// nativeProviderHarnessConfigSet points both providers at the fixture: the
// Spacewave provider's API endpoints, and the local provider's signaling URL
// so standalone sessions pair through the fixture instead of production. The
// entries carry the highest revision so they win the merge with configset.bin.
// With no endpoint set, the build runs on its embedded configuration.
func nativeProviderHarnessConfigSet(
	_ context.Context,
	_ bus.Bus,
	_ *logrus.Entry,
) ([]configset.ConfigSet, error) {
	// Run on the embedded configuration unless a fixture endpoint is set.
	raw := nativeProviderHarnessEndpoint()
	if raw == "" {
		return nil, nil
	}
	endpoint, err := validateNativeProviderHarnessEndpoint(raw)
	if err != nil {
		return nil, err
	}

	// Point the Spacewave provider's API endpoints at the fixture.
	swConf := &provider_spacewave.Config{
		Endpoint:         endpoint,
		AccountEndpoint:  endpoint,
		PublicBaseUrl:    endpoint,
		SigningEnvPrefix: "spacewave",
	}

	// Keep the compiled local provider config and signal via the fixture.
	localConf, err := embeddedProviderLocalConfig()
	if err != nil {
		return nil, err
	}
	localConf.SignalingUrl = endpoint

	// Give both overrides the highest revision so they win the merge.
	return []configset.ConfigSet{{
		"provider-spacewave": configset.NewControllerConfig(math.MaxUint64, swConf),
		"provider-local":     configset.NewControllerConfig(math.MaxUint64, localConf),
	}}, nil
}

// embeddedProviderLocalConfig decodes the provider-local entry compiled into
// configset.bin, so the override changes only its signaling URL.
func embeddedProviderLocalConfig() (*provider_local.Config, error) {
	// Decode the compiled config set embedded in the binary.
	data, err := configSetFS.ReadFile("configset.bin")
	if err != nil {
		return nil, errors.Wrap(err, "read configset.bin")
	}
	set := &configset_proto.ConfigSet{}
	if err := set.UnmarshalVT(data); err != nil {
		return nil, errors.Wrap(err, "decode configset.bin")
	}

	// Decode its provider-local entry.
	entry := set.GetConfigs()["provider-local"]
	if entry == nil {
		return nil, errors.New("configset.bin has no provider-local entry")
	}
	conf := &provider_local.Config{}
	if err := conf.UnmarshalJSON(entry.GetConfig()); err != nil {
		return nil, errors.Wrap(err, "decode provider-local config")
	}
	return conf, nil
}

func validateNativeProviderHarnessEndpoint(endpoint string) (string, error) {
	if endpoint == "" {
		return "", errors.New("native provider harness endpoint is required")
	}
	u, err := url.Parse(endpoint)
	if err != nil {
		return "", errors.Wrap(err, "parse native provider harness endpoint")
	}
	if u.Scheme != "http" {
		return "", errors.New("native provider harness endpoint must use http")
	}
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", errors.New("native provider harness endpoint must not contain credentials, query, or fragment")
	}
	host := u.Hostname()
	if host == "" || u.Port() == "" {
		return "", errors.New("native provider harness endpoint must include a host and port")
	}
	if ip := net.ParseIP(host); ip != nil {
		if !ip.IsLoopback() {
			return "", errors.New("native provider harness endpoint must be loopback or localhost")
		}
	} else if !strings.EqualFold(host, "localhost") {
		return "", errors.New("native provider harness endpoint must be loopback or localhost")
	}
	if u.Path != "" && u.Path != "/" {
		return "", errors.New("native provider harness endpoint must not contain a path")
	}
	port, err := strconv.Atoi(u.Port())
	if err != nil || port < 1 || port > 65535 {
		return "", errors.New("native provider harness endpoint must contain a valid port")
	}
	return endpoint, nil
}

// withNativeProviderHarnessEndpoint makes the harness endpoint win over
// inherited provider environment variables for the duration of one lookup.
func withNativeProviderHarnessEndpoint(endpoint string, fn func() error) error {
	endpoint, err := validateNativeProviderHarnessEndpoint(endpoint)
	if err != nil {
		return err
	}

	old := make(map[string]nativeProviderHarnessEnvValue, len(nativeProviderHarnessEndpointEnv))
	for _, key := range nativeProviderHarnessEndpointEnv {
		value, set := os.LookupEnv(key)
		old[key] = nativeProviderHarnessEnvValue{value: value, set: set}
		value = endpoint
		if key == "SPACEWAVE_CLOUD_SIGNING_ENV_PREFIX" {
			value = "spacewave"
		}
		if err := os.Setenv(key, value); err != nil {
			restoreNativeProviderHarnessEnv(old)
			return errors.Wrapf(err, "set %s", key)
		}
	}
	defer restoreNativeProviderHarnessEnv(old)
	return fn()
}

func restoreNativeProviderHarnessEnv(old map[string]nativeProviderHarnessEnvValue) {
	for key, env := range old {
		if env.set {
			_ = os.Setenv(key, env.value)
		} else {
			_ = os.Unsetenv(key)
		}
	}
}

func newNativeProviderHarnessCommand(getBus func() cli_entrypoint.CliBus) []*aperture_cli.Command {
	return []*aperture_cli.Command{{
		Name:  "native-provider-harness",
		Usage: "inspect the native Spacewave provider in an isolated test build",
		Flags: []aperture_cli.Flag{
			&aperture_cli.BoolFlag{Name: "fetch-cloud-config"},
		},
		Action: func(c *aperture_cli.Context) error {
			endpoint, err := validateNativeProviderHarnessEndpoint(nativeProviderHarnessEndpoint())
			if err != nil {
				return err
			}
			return withNativeProviderHarnessEndpoint(endpoint, func() error {
				cb := getBus()
				if cb == nil {
					return errors.New("native provider harness bus is unavailable")
				}
				prov, provRef, err := provider.ExLookupProvider(c.Context, cb.GetBus(), "spacewave", false, nil)
				if err != nil {
					return errors.Wrap(err, "lookup native Spacewave provider")
				}
				defer provRef.Release()

				swProv, ok := prov.(*provider_spacewave.Provider)
				if !ok {
					return errors.Errorf("native Spacewave provider has type %T", prov)
				}
				if _, err := os.Stdout.WriteString(
					"endpoint=" + swProv.GetEndpoint() + "\n" +
						"account_endpoint=" + swProv.GetAccountEndpoint() + "\n" +
						"public_base_url=" + swProv.GetPublicBaseURL() + "\n",
				); err != nil {
					return err
				}
				if !c.Bool("fetch-cloud-config") {
					return nil
				}
				_, release, err := swProv.GetCloudConfig(c.Context)
				if err != nil {
					return errors.Wrap(err, "fetch native provider cloud config")
				}
				if release != nil {
					defer release()
				}
				_, err = os.Stdout.WriteString("cloud_config=ok\n")
				return err
			})
		},
	}}
}
