package os_system

import (
	"context"
	"strings"
	"testing"

	s4wave_flowgraph "github.com/s4wave/spacewave/sdk/flowgraph"
)

// TestNodeTypeCompileRebootPolicy verifies that os/system node compilation
// honors reboot_policy parameters and rejects unknown values.
func TestNodeTypeCompileRebootPolicy(t *testing.T) {
	// Require reads=true before compiling any os/system node.
	var nt NodeType
	_, err := nt.Compile(context.Background(), &s4wave_flowgraph.PlacedFlowgraphNode{
		EngineID: "eng-1",
		Node: &s4wave_flowgraph.FlowgraphNode{
			ObjectKey: "os/release",
		},
	})
	if err == nil {
		t.Fatal("expected error when reads is false")
	}

	// Verify default and all valid reboot_policy parameter values.
	cases := []struct {
		param string
		want  RebootPolicy
	}{
		{param: "", want: RebootPolicy_REBOOT_POLICY_AUTO_LATEST},
		{param: "auto_latest", want: RebootPolicy_REBOOT_POLICY_AUTO_LATEST},
		{param: "manual", want: RebootPolicy_REBOOT_POLICY_MANUAL},
		{param: "REBOOT_POLICY_MANUAL", want: RebootPolicy_REBOOT_POLICY_MANUAL},
		{param: "maintenance_window", want: RebootPolicy_REBOOT_POLICY_MAINTENANCE_WINDOW},
		{param: "pinned", want: RebootPolicy_REBOOT_POLICY_PINNED},
	}
	for _, tc := range cases {
		params := map[string]string{}
		if tc.param != "" {
			params[RebootPolicyParameter] = tc.param
		}
		confs, err := nt.Compile(context.Background(), &s4wave_flowgraph.PlacedFlowgraphNode{
			EngineID: "eng-1",
			Node: &s4wave_flowgraph.FlowgraphNode{
				ObjectKey:  "os/release",
				Reads:      true,
				Parameters: params,
			},
		})
		if err != nil {
			t.Fatalf("Compile(%q): %v", tc.param, err)
		}
		got, ok := confs["system"].(*Config)
		if !ok {
			t.Fatalf("Compile(%q): unexpected config type %T", tc.param, confs["system"])
		}
		if got.GetRebootPolicy() != tc.want {
			t.Fatalf("Compile(%q): RebootPolicy=%v, want %v", tc.param, got.GetRebootPolicy(), tc.want)
		}
	}

	// Refuse an unknown reboot_policy value rather than defaulting to auto_latest.
	_, err = nt.Compile(context.Background(), &s4wave_flowgraph.PlacedFlowgraphNode{
		EngineID: "eng-1",
		Node: &s4wave_flowgraph.FlowgraphNode{
			ObjectKey:  "os/release",
			Reads:      true,
			Parameters: map[string]string{RebootPolicyParameter: "always"},
		},
	})
	if err == nil || !strings.Contains(err.Error(), "unknown reboot_policy") {
		t.Fatalf("expected unknown reboot_policy error, got %v", err)
	}
}
