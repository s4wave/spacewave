package flowgraph_llm

// CompleteResponse carries the provider's generated output blob and reported spend.
type CompleteResponse struct {
	// Output holds the generated text or HTML bytes written to the output port.
	Output []byte
	// Spend reports the activation's spend units for FlowgraphBound.max_spend.
	Spend uint64
}
