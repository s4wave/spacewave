package os_workspace

import "context"

// CatalogStreamingClient wraps an SRPCWorkspaceAuthoringServiceClient so
// GetCatalog transparently uses StreamCatalog with strict ordered bounded
// reconstruction, giving Go and GLaDOS callers lossless full-catalog support.
type CatalogStreamingClient struct {
	SRPCWorkspaceAuthoringServiceClient
}

// NewCatalogStreamingClient wraps inner so GetCatalog streams via StreamCatalog.
func NewCatalogStreamingClient(inner SRPCWorkspaceAuthoringServiceClient) SRPCWorkspaceAuthoringServiceClient {
	if inner == nil {
		return nil
	}
	return &CatalogStreamingClient{SRPCWorkspaceAuthoringServiceClient: inner}
}

// GetCatalog fetches the complete lossless catalog through StreamCatalog.
func (c *CatalogStreamingClient) GetCatalog(
	ctx context.Context,
	req *GetCatalogRequest,
) (*GetCatalogResponse, error) {
	return GetCatalogStreamed(ctx, c.SRPCWorkspaceAuthoringServiceClient, req)
}

// _ is a type assertion.
var _ SRPCWorkspaceAuthoringServiceClient = (*CatalogStreamingClient)(nil)
