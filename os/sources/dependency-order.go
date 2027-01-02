package os_sources

import (
	"cmp"
	"container/heap"
)

// OrderDependencies orders names with dependencies first. required and optional
// map a name to the names it depends on.
//
// It repeatedly emits the name with the fewest unemitted optional dependencies,
// ties broken by name, among the names whose required dependencies are all
// emitted. That breaks a cycle of optional edges deterministically. It returns
// false when a required dependency is part of a cycle or is not in names.
func OrderDependencies(names []string, required, optional map[string][]string) ([]string, bool) {
	// Count the unemitted dependencies of each name and index its dependents.
	nodes := make(map[string]*dependencyNode, len(names))
	for _, name := range names {
		nodes[name] = &dependencyNode{}
	}
	for name, node := range nodes {
		node.required = len(required[name])
		for _, dep := range required[name] {
			if depNode := nodes[dep]; depNode != nil {
				depNode.requiredBy = append(depNode.requiredBy, name)
			}
		}
		node.optional = len(optional[name])
		for _, dep := range optional[name] {
			if depNode := nodes[dep]; depNode != nil {
				depNode.optionalBy = append(depNode.optionalBy, name)
			}
		}
	}

	// Queue every name that waits on no required dependency.
	var ready dependencyQueue
	for name, node := range nodes {
		if node.required == 0 {
			ready = append(ready, dependencyCandidate{name: name, optional: node.optional})
		}
	}
	heap.Init(&ready)

	// Emit the best candidate and requeue each dependent whose counts dropped.
	// An entry its name outran stays queued and is skipped as already emitted.
	ordered := make([]string, 0, len(nodes))
	requeue := func(name string) {
		if node := nodes[name]; !node.emitted && node.required == 0 {
			heap.Push(&ready, dependencyCandidate{name: name, optional: node.optional})
		}
	}
	for ready.Len() != 0 {
		name := heap.Pop(&ready).(dependencyCandidate).name
		node := nodes[name]
		if node.emitted {
			continue
		}
		node.emitted = true
		ordered = append(ordered, name)
		for _, dependent := range node.requiredBy {
			nodes[dependent].required--
			requeue(dependent)
		}
		for _, dependent := range node.optionalBy {
			nodes[dependent].optional--
			requeue(dependent)
		}
	}
	return ordered, len(ordered) == len(nodes)
}

// dependencyNode is one name's state while OrderDependencies runs.
type dependencyNode struct {
	// required and optional count the unemitted dependencies.
	required, optional int
	// requiredBy and optionalBy list the names that depend on this one.
	requiredBy, optionalBy []string
	// emitted reports that the name is already ordered.
	emitted bool
}

// dependencyCandidate is a queued name with its optional count at that time.
type dependencyCandidate struct {
	name     string
	optional int
}

// dependencyQueue is a min-heap by optional count, then name.
type dependencyQueue []dependencyCandidate

// Len returns the number of queued candidates.
func (q dependencyQueue) Len() int { return len(q) }

// Less orders candidates by optional count, then name.
func (q dependencyQueue) Less(i, j int) bool {
	return cmp.Or(cmp.Compare(q[i].optional, q[j].optional), cmp.Compare(q[i].name, q[j].name)) < 0
}

// Swap exchanges two candidates.
func (q dependencyQueue) Swap(i, j int) { q[i], q[j] = q[j], q[i] }

// Push appends a candidate for the heap package.
func (q *dependencyQueue) Push(v any) { *q = append(*q, v.(dependencyCandidate)) }

// Pop removes the last candidate for the heap package.
func (q *dependencyQueue) Pop() any {
	last := len(*q) - 1
	v := (*q)[last]
	*q = (*q)[:last]
	return v
}
