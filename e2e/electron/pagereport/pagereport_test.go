//go:build !skip_e2e && !js

package pagereport

import (
	"strings"
	"testing"
	"time"

	"github.com/pkg/errors"
)

// fakePage answers Evaluate with a fixed result once release is closed.
type fakePage struct {
	url     string
	state   any
	err     error
	release chan struct{}
}

// Evaluate returns the fixed result, after release when it is set.
func (p *fakePage) Evaluate(string, ...any) (any, error) {
	if p.release != nil {
		<-p.release
	}
	return p.state, p.err
}

// URL returns the fixed page URL.
func (p *fakePage) URL() string { return p.url }

// TestDescribeReportsEveryPage covers a live page, a failed evaluation and a
// renderer that never answers.
func TestDescribeReportsEveryPage(t *testing.T) {
	// Put the hung page first, so that it would hide the others if they waited
	// for it.
	hung := make(chan struct{})
	defer close(hung)
	report := Describe([]*fakePage{
		{url: "app://hung", release: hung},
		{url: "app://live", state: `{"text":"Failed to load module"}`},
		{url: "app://gone", err: errors.New("execution context was destroyed")},
	}, 50*time.Millisecond)

	// Require one line per page, each with the page's URL and its state.
	lines := strings.Split(report, "\n")
	if len(lines) != 3 {
		t.Fatalf("got %d lines, want 3: %q", len(lines), report)
	}
	for i, want := range [][2]string{
		{"app://hung", "did not answer within 50ms"},
		{"app://live", "Failed to load module"},
		{"app://gone", "execution context was destroyed"},
	} {
		if !strings.Contains(lines[i], want[0]) || !strings.Contains(lines[i], want[1]) {
			t.Fatalf("line %d is %q, want %q and %q", i, lines[i], want[0], want[1])
		}
	}
}

// TestDescribeReportsNoPages requires a report when no page is open.
func TestDescribeReportsNoPages(t *testing.T) {
	if got := Describe[*fakePage](nil, time.Second); got != "no app pages are open" {
		t.Fatalf("unexpected report %q", got)
	}
}
