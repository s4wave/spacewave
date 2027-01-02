package os_build_showinfo

import (
	"fmt"
	"testing"
)

// BenchmarkBuildPreview previews n packages below one image package, where each
// package depends on one other.
func BenchmarkBuildPreview(b *testing.B) {
	for _, n := range []int{400, 4000} {
		// Build a balanced dependency tree under the image package.
		pins := &BuildPins{GlobalConfigDigest: "c", BuildrootRevision: "r", BuildEnvDigest: "e", ResolverVersion: "1"}
		nodes := map[string]*PackageNode{"image": {Name: "image"}}
		for i := range n {
			name := fmt.Sprintf("pkg-%05d", i)
			node := &PackageNode{Name: name}
			if i != 0 {
				node.Dependencies = []string{fmt.Sprintf("pkg-%05d", (i-1)/2)}
			}
			nodes[name] = node
			if 2*i+1 >= n {
				nodes["image"].Dependencies = append(nodes["image"].Dependencies, name)
			}
		}
		graph, err := buildPackageGraph(nodes, pins)
		if err != nil {
			b.Fatal(err)
		}

		// Preview the whole graph once per iteration.
		b.Run(fmt.Sprintf("n=%d", n), func(b *testing.B) {
			for b.Loop() {
				if _, err := BuildPreview(graph, nil, nil, []string{"image"}, nil); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

// TestBuildPreviewPlanOfSharedDependencies pins the plan of a graph with shared
// dependencies and two roots, including its paths and invalidations.
func TestBuildPreviewPlanOfSharedDependencies(t *testing.T) {
	// Build two roots that share a chain.
	pins := &BuildPins{GlobalConfigDigest: "c", BuildrootRevision: "r", BuildEnvDigest: "e", ResolverVersion: "1"}
	graph, err := buildPackageGraph(map[string]*PackageNode{
		"app":   {Name: "app", Dependencies: []string{"libb", "libc"}},
		"tool":  {Name: "tool", Dependencies: []string{"liba"}},
		"liba":  {Name: "liba", Dependencies: []string{"libc"}},
		"libb":  {Name: "libb", Dependencies: []string{"libc"}},
		"libc":  {Name: "libc"},
		"extra": {Name: "extra", Dependencies: []string{"app"}},
	}, pins)
	if err != nil {
		t.Fatal(err)
	}

	// Describe each package's paths and invalidations in order.
	plan, err := BuildPreview(graph, nil, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	var got string
	for _, node := range plan.Nodes {
		got += fmt.Sprintln(node.Name, node.WhyNeeded, node.Invalidates)
	}
	const want = `libc [[extra app libc] [tool liba libc]] [liba libb app extra tool]
liba [[tool liba]] [tool]
libb [[extra app libb]] [app extra]
app [[extra app]] [extra]
extra [[extra]] []
tool [[tool]] []
`
	if got != want {
		t.Fatalf("preview =\n%swant\n%s", got, want)
	}
}
