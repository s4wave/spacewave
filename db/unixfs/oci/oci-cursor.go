package unixfs_oci

import (
	"net/http"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_overlay "github.com/s4wave/spacewave/db/unixfs/overlay"
	unixfs_tar "github.com/s4wave/spacewave/db/unixfs/tar"
)

// NewRemoteTarLayer opens an uncompressed OCI tar layer at url as a read-only
// TarFSCursor backed by on-demand HTTP Range requests.
func NewRemoteTarLayer(
	client *http.Client,
	url string,
	size int64,
	headers http.Header,
) (*unixfs_tar.TarFSCursor, *HTTPRangeReaderAt, error) {
	// Create the on-demand range reader for the remote layer blob.
	ra, err := NewHTTPRangeReaderAt(client, url, size, headers)
	if err != nil {
		return nil, nil, err
	}

	// Parse only the tar headers over the range reader; file payloads stay remote.
	cursor, err := unixfs_tar.NewTarFSCursor(ra, size)
	if err != nil {
		return nil, nil, err
	}
	return cursor, ra, nil
}

// NewLayerStackCursor stacks ordered OCI layer cursors (bottom to top) into
// one read-only FSCursor using OverlayFSCursor.
func NewLayerStackCursor(layers []unixfs.FSCursor) (unixfs.FSCursor, error) {
	// Require at least one layer to form a root cursor.
	if len(layers) == 0 {
		return nil, errors.New("at least one OCI layer cursor is required")
	}

	// Fold layers bottom-to-top so higher layers override lower ones.
	root := layers[0]
	for _, upper := range layers[1:] {
		root = unixfs_overlay.NewOverlayFSCursor(root, upper)
	}
	return root, nil
}
