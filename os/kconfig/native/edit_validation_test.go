package os_kconfig_native

import (
	"path/filepath"
	"testing"

	os_kconfig "github.com/s4wave/spacewave/os/kconfig"
)

// TestEvaluateRefusesEditsThatAddAssignments requires an edit to write only the
// assignment it names.
func TestEvaluateRefusesEditsThatAddAssignments(t *testing.T) {
	const domain = os_kconfig.KconfigDomain_KCONFIG_DOMAIN_LINUX
	for _, tc := range []struct {
		name, symbol, value string
		valid               bool
	}{
		{name: "plain", symbol: "WIREGUARD", value: "m", valid: true},
		{name: "string with spaces", symbol: "CONFIG_LOCALVERSION", value: "-my build", valid: true},
		{name: "line break in value", symbol: "CONFIG_NR_CPUS", value: "64\nCONFIG_MODULES=n"},
		{name: "assignment in name", symbol: "CONFIG_NET=y\nCONFIG_MODULES", value: "n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := validateAndSnapshotRequest(&os_kconfig.EvaluateRequest{
				Domain:     domain,
				ScratchDir: filepath.Join(t.TempDir(), "scratch"),
				Edits:      []*os_kconfig.KconfigEdit{{Domain: domain, SymbolName: tc.symbol, Value: tc.value}},
			})
			if (err == nil) != tc.valid {
				t.Fatalf("validation error = %v, want valid %v", err, tc.valid)
			}
		})
	}
}
