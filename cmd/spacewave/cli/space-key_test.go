//go:build !js

package spacewave_cli

import (
	"errors"
	"strings"
	"testing"

	s4wave_session "github.com/s4wave/spacewave/sdk/session"
)

// TestLegacyGrantResultStatus checks the status the check-legacy-grants
// command reports for each kind of result.
func TestLegacyGrantResultStatus(t *testing.T) {
	// Map each result to its expected status.
	legacyAt := func(owner bool, current uint64, legacy ...uint64) *s4wave_session.CheckSpaceLegacyGrantsResponse {
		resp := &s4wave_session.CheckSpaceLegacyGrantsResponse{Owner: owner, CurrentEpoch: current}
		for epoch := uint64(0); epoch <= current; epoch++ {
			check := &s4wave_session.SpaceKeyEpochGrantCheck{Epoch: epoch, Held: true}
			for _, l := range legacy {
				check.Legacy = check.Legacy || l == epoch
			}
			resp.Epochs = append(resp.Epochs, check)
		}
		return resp
	}
	cases := []struct {
		res  legacyGrantResult
		want string
	}{
		{legacyGrantResult{resp: legacyAt(true, 0, 0)}, "legacy: run space rotate-key"},
		{legacyGrantResult{resp: legacyAt(false, 0, 0)}, "legacy: ask an owner to run space rotate-key"},
		{legacyGrantResult{resp: legacyAt(true, 1, 0)}, "current; older epochs legacy"},
		{legacyGrantResult{resp: legacyAt(true, 1)}, "current"},
		{legacyGrantResult{err: errors.New("not mounted")}, "error: not mounted"},
	}

	// Each result reports its status in the table and the JSON output.
	for _, c := range cases {
		if got := c.res.status(); got != c.want {
			t.Errorf("status = %q, want %q", got, c.want)
		}
		data, err := marshalLegacyGrantResults([]legacyGrantResult{c.res})
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(data), `"status":"`+c.want+`"`) {
			t.Errorf("json %s lacks status %q", data, c.want)
		}
	}
}
