package os_workspace_authoring

import (
	os_workspace "github.com/s4wave/spacewave/os/workspace"
)

// StreamCatalog streams the complete pinned DomainCatalog as ordered, bounded
// protobuf chunks without lossy compaction.
func (c *AuthoringController) StreamCatalog(
	req *os_workspace.GetCatalogRequest,
	strm os_workspace.SRPCWorkspaceAuthoringService_StreamCatalogStream,
) error {
	// Load the complete native DomainCatalog and emit bounded verified chunks.
	resp, err := c.GetCatalog(strm.Context(), req)
	if err != nil {
		return err
	}
	return os_workspace.SendCatalogChunks(resp.GetCatalog(), os_workspace.DefaultCatalogChunkBytes, strm.Send)
}
