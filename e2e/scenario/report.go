package scenario

import (
	"strings"

	"github.com/pkg/errors"
)

// Report contains one row for every scenario in the registry.
type Report struct {
	// Rows holds one result row per scenario in declaration order.
	Rows []Row
}

// String renders the discovered-scenario report as a stable, line-oriented
// table suitable for CI logs and artifacts.
func (r Report) String() string {
	var b strings.Builder
	b.WriteString("SCENARIO\tRUNTIME\tSTATUS\tREASON\n")
	for _, row := range r.Rows {
		b.WriteString(row.Scenario)
		b.WriteByte('\t')
		b.WriteString(row.Runtime)
		b.WriteByte('\t')
		b.WriteString(string(row.Status))
		b.WriteByte('\t')
		b.WriteString(row.Reason)
		b.WriteByte('\n')
	}
	return b.String()
}

func (r *Report) setRow(row Row) {
	for index := range r.Rows {
		if r.Rows[index].Scenario == row.Scenario && r.Rows[index].Runtime == row.Runtime {
			r.Rows[index] = row
			return
		}
	}
}

// Row returns a report row, or a zero row when it is absent.
func (r Report) Row(scenario string, runtimeName string) Row {
	for _, row := range r.Rows {
		if row.Scenario == scenario && row.Runtime == runtimeName {
			return row
		}
	}
	return Row{}
}

// ValidateExpected fails when an aggregate-required row is absent, unselected,
// or failed. SKIP is a valid coverage row when the runtime declares a control
// unsupported and includes the reason in the report.
func (r Report) ValidateExpected(expected []Expectation) error {
	for _, want := range expected {
		row := r.Row(want.Scenario, want.Runtime)
		if row.Scenario == "" {
			return errors.Errorf("expected scenario row is missing: %s on %s", want.Scenario, want.Runtime)
		}
		if row.Status == StatusNotRun {
			return errors.Errorf("expected scenario %s on %s was not run: %s", want.Scenario, want.Runtime, row.Reason)
		}
		if row.Status == StatusFail {
			return errors.Errorf("expected scenario %s on %s failed: %s", want.Scenario, want.Runtime, row.Reason)
		}
	}
	return nil
}
