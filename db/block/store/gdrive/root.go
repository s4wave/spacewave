package block_store_gdrive

import (
	"context"
	"net/http"
	"net/url"
	"strconv"

	"github.com/pkg/errors"
	block_store_s3 "github.com/s4wave/spacewave/db/block/store/s3"
)

// MyDriveFolderID is the id alias of the top folder of the user's My Drive.
const MyDriveFolderID = "root"

// ErrRootNotFolder is returned when the root folder id names a file.
var ErrRootNotFolder = errors.New("google drive root folder id names a file, not a folder")

// EnsureFolder returns the id of the earliest folder named name in the parent
// folder, creating it when none exists.
func (c *Client) EnsureFolder(ctx context.Context, parentID, name string) (string, error) {
	// Take the folder already made, as by an earlier sign-in.
	f, err := c.queryFolder(ctx, parentID, name)
	if err != nil {
		return "", errors.Wrapf(err, "find folder %s", name)
	}
	if f != nil {
		return f.id, nil
	}

	// Create it.
	f, err = c.createFolder(ctx, parentID, name)
	if err != nil {
		return "", err
	}
	return f.id, nil
}

// CheckRoot checks that the credential reads the root folder: it reads the
// folder's metadata and lists one page of its children.
func (c *Client) CheckRoot(ctx context.Context) error {
	// Take the root folder's id.
	c.mtx.Lock()
	rootID := c.folders[""].id
	c.mtx.Unlock()

	// Read the root folder's metadata.
	var root *driveFile
	err := c.retry(ctx, func() error {
		// Build the metadata request of the folder.
		req, err := http.NewRequest(http.MethodGet, c.filesURL+"/"+url.PathEscape(rootID)+"?supportsAllDrives=true&fields="+url.QueryEscape(fileFields), nil)
		if err != nil {
			return err
		}

		// Send it and decode the folder.
		resp, err := c.send(ctx, false, req)
		if err != nil {
			return err
		}
		root, err = c.decodeFile(ctx, resp)
		return err
	})
	if errors.Is(err, block_store_s3.ErrNotFound) {
		return errors.Wrapf(err, "google drive root folder %s is not visible to the app", rootID)
	}
	if err != nil {
		return errors.Wrap(err, "read google drive root folder")
	}
	if root.MimeType != folderMimeType {
		return ErrRootNotFolder
	}

	// List one page of its children.
	params := url.Values{
		"q":                         {quote(rootID) + " in parents and trashed=false"},
		"pageSize":                  {strconv.Itoa(1)},
		"fields":                    {listFields},
		"supportsAllDrives":         {"true"},
		"includeItemsFromAllDrives": {"true"},
	}
	err = c.retry(ctx, func() error {
		_, _, err := c.listPage(ctx, params)
		return err
	})
	return errors.Wrap(err, "list google drive root folder")
}
