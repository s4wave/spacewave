//go:build !js

package s4wave_flowgraph_test

import (
	"testing"

	flowgraph "github.com/s4wave/spacewave/sdk/flowgraph"
)

// TestFlowgraphCatalog applies every preset and adds every template through the
// Resource, and finds the graph again from the object a preset binds.
func TestFlowgraphCatalog(t *testing.T) {
	// Read the catalog of an empty graph.
	client, engine, invoker := setupFlowgraphClient(t)
	const key = "flowgraph/first"
	graph := mountFlowgraph(t, client, invoker, key)
	catalog, err := graph.GetFlowgraphCatalog(t.Context(), &flowgraph.GetFlowgraphCatalogRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if len(catalog.GetTemplates()) < 4 || len(catalog.GetPresets()) == 0 {
		t.Fatalf("catalog has %d templates and %d presets", len(catalog.GetTemplates()), len(catalog.GetPresets()))
	}

	// Each preset and template is an edit the graph accepts.
	for _, preset := range catalog.GetPresets() {
		if _, err := graph.UpdateFlowgraph(t.Context(), preset.GetEdit()); err != nil {
			t.Fatalf("preset %s: %v", preset.GetId(), err)
		}
	}
	for _, template := range catalog.GetTemplates() {
		if template.GetName() == "" {
			t.Fatalf("template %s has no name", template.GetNode().GetTypeId())
		}
		if _, err := graph.UpdateFlowgraph(t.Context(), &flowgraph.UpdateFlowgraphRequest{
			SetNodes: map[string]*flowgraph.FlowgraphNode{"added": template.GetNode()},
		}); err != nil {
			t.Fatalf("template %s: %v", template.GetName(), err)
		}
	}

	// The object the preset writes leads back to its node, and an object no
	// graph uses leads nowhere.
	tx, err := engine.NewTransaction(t.Context(), false)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Discard()
	uses, err := flowgraph.ReadObjectUses(t.Context(), tx, key+"/latest")
	if err != nil {
		t.Fatal(err)
	}
	if len(uses) != 1 || uses[0] != (flowgraph.ObjectUse{FlowgraphKey: key, NodeID: "latest"}) {
		t.Fatalf("uses = %v, want the latest node of %s", uses, key)
	}
	if uses, err := flowgraph.ReadObjectUses(t.Context(), tx, "device/laptop"); err != nil || len(uses) != 0 {
		t.Fatalf("unused Device has uses %v, %v", uses, err)
	}
}
