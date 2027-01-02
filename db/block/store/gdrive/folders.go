package block_store_gdrive

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/pkg/errors"
	block_store_s3 "github.com/s4wave/spacewave/db/block/store/s3"
)

// folder is a known Drive folder on a key path.
type folder struct {
	// id is the folder's file ID.
	id string
	// files holds the folder's known files by name, every duplicate
	// included. A listing of the folder replaces it.
	files map[string][]*driveFile
}

// folderLookup is a folder resolution in flight, which other callers of
// the path wait on.
type folderLookup struct {
	done chan struct{}
	f    *folder
	err  error
}

// quote renders v as a quoted string of a Drive query.
func quote(v string) string {
	return "'" + strings.NewReplacer("\\", "\\\\", "'", "\\'").Replace(v) + "'"
}

// resolveFolder returns the folder at the slash path dir below the root,
// creating the missing folders when create is set. Without create, a missing
// folder is nil and is not cached, as another writer may create it.
func (c *Client) resolveFolder(ctx context.Context, dir string, create bool) (*folder, error) {
	for {
		// Take the cached folder, or wait on a resolution in flight.
		c.mtx.Lock()
		if f := c.folders[dir]; f != nil {
			c.mtx.Unlock()
			return f, nil
		}
		if l := c.lookups[dir]; l != nil {
			c.mtx.Unlock()
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-l.done:
			}
			if !create && l.err == nil && l.f == nil {
				return nil, nil
			}
			continue
		}
		l := &folderLookup{done: make(chan struct{})}
		c.lookups[dir] = l
		c.mtx.Unlock()

		// Resolve the folder outside the lock and publish the result.
		l.f, l.err = c.findFolder(ctx, dir, create)
		c.mtx.Lock()
		delete(c.lookups, dir)
		if l.f != nil {
			if known := c.folders[dir]; known != nil {
				l.f = known
			} else {
				c.folders[dir] = l.f
			}
		}
		c.mtx.Unlock()
		close(l.done)
		return l.f, l.err
	}
}

// findFolder looks up the folder at dir under its resolved parent, and
// creates it when missing and create is set.
func (c *Client) findFolder(ctx context.Context, dir string, create bool) (*folder, error) {
	// Resolve the parent folder first.
	parentDir, name := "", dir
	if i := strings.LastIndexByte(dir, '/'); i >= 0 {
		parentDir, name = dir[:i], dir[i+1:]
	}
	parent, err := c.resolveFolder(ctx, parentDir, create)
	if err != nil || parent == nil {
		return nil, err
	}

	// Take the earliest folder of the name under the parent.
	f, err := c.queryFolder(ctx, parent.id, name)
	if err != nil || f != nil || !create {
		return f, err
	}

	// Create the folder, looking again after a create whose reply was lost.
	return c.createFolder(ctx, parent.id, name)
}

// queryFolder returns the earliest folder named name in the parent, or nil.
func (c *Client) queryFolder(ctx context.Context, parentID, name string) (*folder, error) {
	// List the folders of the name.
	q := quote(parentID) + " in parents and name=" + quote(name) + " and mimeType=" + quote(folderMimeType) + " and trashed=false"
	var found []*driveFile
	err := c.listQuery(ctx, q, func(f *driveFile) {
		found = append(found, f)
	})
	if err != nil || len(found) == 0 {
		return nil, err
	}

	// Pick the earliest, so every client settles on the same duplicate.
	return &folder{id: earliest(found).ID}, nil
}

// earliest returns the first created of the files, by ID on a tie.
func earliest(files []*driveFile) *driveFile {
	return slices.MinFunc(files, func(a, b *driveFile) int {
		if c := a.created().Compare(b.created()); c != 0 {
			return c
		}
		return strings.Compare(a.ID, b.ID)
	})
}

// createFolder creates the folder named name in the parent, and after a
// create whose effect is unknown looks for it before creating again.
//
// Invariant: it returns the folder every client resolves the name to. Another
// client may create the name at the same time, and a file put in any but the
// earliest folder is one no later client finds.
func (c *Client) createFolder(ctx context.Context, parentID, name string) (*folder, error) {
	// Create the folder, checking first after a create whose reply was lost.
	meta := (&driveFile{Name: name, MimeType: folderMimeType, Parents: []string{parentID}}).marshal()
	var made *folder
	ambiguous := false
	err := c.retry(ctx, func() error {
		// Look for the folder an unanswered create may have made.
		if ambiguous {
			f, err := c.queryFolder(ctx, parentID, name)
			if err != nil || f != nil {
				made = f
				return err
			}
		}

		// Create it, noting whether a failure left its effect unknown.
		var err error
		made, err = c.createFolderOnce(ctx, meta)
		ambiguous = effectUnknown(err)
		return err
	})
	if err != nil {
		return nil, errors.Wrapf(err, "create folder %s", name)
	}

	// Take the earliest folder of the name, which another client may have made.
	f, err := c.queryFolder(ctx, parentID, name)
	if err != nil {
		return nil, errors.Wrapf(err, "find folder %s", name)
	}
	if f != nil {
		return f, nil
	}
	return made, nil
}

// createFolderOnce sends one folder create.
func (c *Client) createFolderOnce(ctx context.Context, meta []byte) (*folder, error) {
	// Send the folder's metadata.
	req, err := http.NewRequest(http.MethodPost, c.filesURL+"?supportsAllDrives=true&fields="+url.QueryEscape(fileFields), bytes.NewReader(meta))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json; charset=UTF-8")
	resp, err := c.send(ctx, false, req)
	if err != nil {
		return nil, err
	}

	// Read the created folder's ID.
	got, err := c.decodeFile(ctx, resp)
	if err != nil {
		return nil, err
	}
	return &folder{id: got.ID}, nil
}

// listQuery calls fn with every file the query matches, a page at a time.
func (c *Client) listQuery(ctx context.Context, q string, fn func(*driveFile)) error {
	params := url.Values{
		"q":                         {q},
		"pageSize":                  {strconv.Itoa(listPageSize)},
		"fields":                    {listFields},
		"supportsAllDrives":         {"true"},
		"includeItemsFromAllDrives": {"true"},
	}
	for {
		// Fetch the next page, retrying until it reads whole.
		var files []*driveFile
		var next string
		err := c.retry(ctx, func() error {
			var err error
			files, next, err = c.listPage(ctx, params)
			return err
		})
		if err != nil {
			return err
		}

		// Report its files and continue while pages remain.
		for _, f := range files {
			fn(f)
		}
		if next == "" {
			return nil
		}
		params.Set("pageToken", next)
	}
}

// listPage fetches one files.list page.
func (c *Client) listPage(ctx context.Context, params url.Values) ([]*driveFile, string, error) {
	// Send the listing request.
	req, err := http.NewRequest(http.MethodGet, c.filesURL+"?"+params.Encode(), nil)
	if err != nil {
		return nil, "", err
	}
	resp, err := c.send(ctx, false, req)
	if err != nil {
		return nil, "", err
	}

	// Read and parse the whole page.
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, "", c.readError(ctx, err)
	}
	return parsePage(data)
}

// walkFolder lists the folder at dir, refreshes its cached files and
// subfolders, and calls emit with each object whose name starts with
// namePrefix, descending into the matching subfolders.
func (c *Client) walkFolder(ctx context.Context, dir string, fld *folder, namePrefix string, emit func(key string, size int64)) error {
	// List the folder's children whole.
	files := make(map[string][]*driveFile)
	subdirs := make(map[string][]*driveFile)
	err := c.listQuery(ctx, quote(fld.id)+" in parents and trashed=false", func(f *driveFile) {
		if f.MimeType == folderMimeType {
			subdirs[f.Name] = append(subdirs[f.Name], f)
		} else {
			files[f.Name] = append(files[f.Name], f)
		}
	})
	if err != nil {
		return err
	}

	// Replace the folder's cached files and learn its subfolders.
	var below []string
	c.mtx.Lock()
	fld.files = files
	for name, dups := range subdirs {
		sub := joinDir(dir, name)
		if c.folders[sub] == nil {
			c.folders[sub] = &folder{id: earliest(dups).ID}
		}
		if strings.HasPrefix(name, namePrefix) {
			below = append(below, sub)
		}
	}
	subFolders := make([]*folder, len(below))
	for i, sub := range below {
		subFolders[i] = c.folders[sub]
	}
	c.mtx.Unlock()

	// Report each name's resolved file.
	for name, dups := range files {
		if !strings.HasPrefix(name, namePrefix) {
			continue
		}
		key := joinDir(dir, name)
		if f := pick(key, dups); f != nil {
			emit(key, f.size())
		}
	}

	// Descend into the matching subfolders.
	for i, sub := range below {
		if err := c.walkFolder(ctx, sub, subFolders[i], "", emit); err != nil {
			return err
		}
	}
	return nil
}

// joinDir joins a folder path and a name.
func joinDir(dir, name string) string {
	if dir == "" {
		return name
	}
	return dir + "/" + name
}

// valid reports whether a file holds what its appProperties describe for
// key: its size and MD5 match them.
func valid(key string, f *driveFile) bool {
	p := f.AppProperties
	return p != nil && p[propKey] == key && f.Size != "" && f.MD5Checksum != "" &&
		p[propSize] == f.Size && p[propMD5] == f.MD5Checksum
}

// pick resolves the files of a key's name to the newest valid one, or nil.
func pick(key string, files []*driveFile) *driveFile {
	var best *driveFile
	for _, f := range files {
		if !valid(key, f) {
			continue
		}
		if best == nil || f.created().After(best.created()) || (f.created().Equal(best.created()) && f.ID > best.ID) {
			best = f
		}
	}
	return best
}

// lookupFile resolves a key to its folder and file, querying Drive for a
// name the cache does not resolve. A key without a valid file is
// ErrNotFound.
func (c *Client) lookupFile(ctx context.Context, key string) (*folder, *driveFile, error) {
	// Find the key's folder without creating it.
	dir, name, err := splitKey(key)
	if err != nil {
		return nil, nil, err
	}
	fld, err := c.resolveFolder(ctx, dir, false)
	if err != nil {
		return nil, nil, errors.Wrapf(err, "resolve %s", key)
	}
	if fld == nil {
		return nil, nil, errors.Wrap(block_store_s3.ErrNotFound, key)
	}

	// Resolve the name from the cache.
	c.mtx.Lock()
	f := pick(key, fld.files[name])
	c.mtx.Unlock()
	if f != nil {
		return fld, f, nil
	}

	// Query the name, which another writer may have added since.
	f, err = c.queryFile(ctx, fld, key, name)
	if err != nil {
		return nil, nil, errors.Wrapf(err, "resolve %s", key)
	}
	if f == nil {
		return nil, nil, errors.Wrap(block_store_s3.ErrNotFound, key)
	}
	return fld, f, nil
}

// queryFile lists the files named name in the folder, caches them, and
// returns the key's resolved file or nil.
func (c *Client) queryFile(ctx context.Context, fld *folder, key, name string) (*driveFile, error) {
	// List every file of the name.
	q := quote(fld.id) + " in parents and name=" + quote(name) + " and trashed=false"
	var found []*driveFile
	err := c.listQuery(ctx, q, func(f *driveFile) {
		if f.MimeType != folderMimeType {
			found = append(found, f)
		}
	})
	if err != nil {
		return nil, err
	}

	// Cache them in place of the known files of the name and resolve.
	c.mtx.Lock()
	defer c.mtx.Unlock()
	if fld.files == nil {
		fld.files = make(map[string][]*driveFile)
	}
	fld.files[name] = found
	return pick(key, found), nil
}

// addFile caches a file the client uploaded.
func (c *Client) addFile(fld *folder, f *driveFile) {
	c.mtx.Lock()
	defer c.mtx.Unlock()
	if fld.files == nil {
		fld.files = make(map[string][]*driveFile)
	}
	if !slices.ContainsFunc(fld.files[f.Name], func(o *driveFile) bool { return o.ID == f.ID }) {
		fld.files[f.Name] = append(fld.files[f.Name], f)
	}
}

// forgetFile drops a cached file Drive no longer serves.
func (c *Client) forgetFile(fld *folder, f *driveFile) {
	c.mtx.Lock()
	defer c.mtx.Unlock()
	if fld.files == nil {
		return
	}
	fld.files[f.Name] = slices.DeleteFunc(fld.files[f.Name], func(o *driveFile) bool { return o.ID == f.ID })
}
