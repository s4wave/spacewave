package flowgraph_run_test

import (
	"context"
	"sync"

	s4wave_flowgraph "github.com/s4wave/spacewave/sdk/flowgraph"
	flowgraph_run "github.com/s4wave/spacewave/sdk/flowgraph/run"
)

// fakeActionSink counts every live downstream action dispatched during tests so
// rule previews prove zero output calls while live runs prove actual delivery.
type fakeActionSink struct {
	// mtx guards dispatched.
	mtx sync.Mutex
	// dispatched records every action sent to this output.
	dispatched []*s4wave_flowgraph.FlowgraphRuleAction
}

// newFakeActionSink constructs an empty call-counting output sink.
func newFakeActionSink() *fakeActionSink {
	return &fakeActionSink{}
}

// Send records one dispatched action.
func (s *fakeActionSink) Send(_ context.Context, action *s4wave_flowgraph.FlowgraphRuleAction) error {
	s.mtx.Lock()
	defer s.mtx.Unlock()
	s.dispatched = append(s.dispatched, action.CloneVT())
	return nil
}

// calls returns the total number of actions sent to this output.
func (s *fakeActionSink) calls() int {
	s.mtx.Lock()
	defer s.mtx.Unlock()
	return len(s.dispatched)
}

// actions returns a cloned slice of every action sent to this output.
func (s *fakeActionSink) actions() []*s4wave_flowgraph.FlowgraphRuleAction {
	s.mtx.Lock()
	defer s.mtx.Unlock()
	out := make([]*s4wave_flowgraph.FlowgraphRuleAction, 0, len(s.dispatched))
	for _, act := range s.dispatched {
		out = append(out, act.CloneVT())
	}
	return out
}

// _ is a type assertion.
var _ flowgraph_run.RuleActionSink = (*fakeActionSink)(nil)
