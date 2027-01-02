// Package block_store_gdrive stores the objects of a block_store_s3.PackStore
// as files in a Google Drive folder through the Drive v3 REST API.
//
// A Client holds one root folder. Each slash segment of a key before the last
// names a folder below it, created on first write, and the last names the
// file. Uploads of up to one chunk go in one multipart request; larger ones go
// through a resumable session in chunks, so a file becomes visible only once
// its upload completes. Each file carries its key, size, MD5 and SHA-256 in
// its appProperties. Drive allows several files of one name, as a retried
// create whose reply was lost leaves, so a key resolves to the newest file
// whose size and MD5 match its appProperties and ignores the rest.
//
// Backups made through a Client never delete: DeleteObject refuses.
package block_store_gdrive

import (
	"context"
	"net/http"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/pkg/errors"
	block_store_s3 "github.com/s4wave/spacewave/db/block/store/s3"
)

// DefaultEndpoint is the Google APIs base URL.
const DefaultEndpoint = "https://www.googleapis.com"

// DefaultChunkSize is the resumable upload chunk and the largest object sent
// in one multipart request.
const DefaultChunkSize = 8 << 20

// ChunkUnit is the multiple Drive requires of every resumable chunk but the
// last.
const ChunkUnit = 256 << 10

const (
	// DefaultMinBackoff is the first backoff of a retried operation.
	DefaultMinBackoff = 250 * time.Millisecond
	// DefaultMaxBackoff is the longest backoff of a retried operation.
	DefaultMaxBackoff = 32 * time.Second
	// DefaultMaxAttempts is the attempts one operation makes.
	DefaultMaxAttempts = 10
	// DefaultCallTimeout is how long one attempt waits for Drive's answer,
	// counting the request body it sends. A request carries at most one upload
	// chunk, so a connection that takes this long has stalled.
	DefaultCallTimeout = 5 * time.Minute
)

// folderMimeType is the MIME type of a Drive folder.
const folderMimeType = "application/vnd.google-apps.folder"

// listPageSize is the largest page files.list returns.
const listPageSize = 1000

// fileFields are the file fields the client reads, and listFields the fields
// of a listing page.
const (
	fileFields = "id,name,mimeType,size,md5Checksum,appProperties,createdTime"
	listFields = "nextPageToken,files(" + fileFields + ")"
)

// The appProperties each uploaded file carries.
const (
	propKey    = "swKey"
	propSize   = "swSize"
	propMD5    = "swMd5"
	propSHA256 = "swSha256"
)

// Config configures a Client.
type Config struct {
	// RootFolderID is the Drive folder holding every object.
	RootFolderID string
	// Credential names the OAuth credential the client calls with. Clients
	// with one Credential share one pacer. Empty gives the client a pacer of
	// its own.
	Credential string
	// Token returns the OAuth access token each request carries. Nil sends
	// none, for an HTTPClient that authorizes its requests itself.
	Token func(ctx context.Context) (string, error)
	// Unauthorized is called with the access token of a request Drive
	// answered 401 when set, so Token refreshes it. The client then retries
	// the call, which ends when the refresh fails.
	Unauthorized func(accessToken string)
	// Endpoint is the API base URL. Empty uses DefaultEndpoint.
	Endpoint string
	// HTTPClient sends the requests. Nil uses http.DefaultClient.
	HTTPClient *http.Client
	// ChunkSize is the resumable upload chunk and the largest multipart
	// upload. Zero uses DefaultChunkSize. It must be a multiple of ChunkUnit.
	ChunkSize int
	// MinBackoff is the first backoff of a retried operation. Zero uses
	// DefaultMinBackoff.
	MinBackoff time.Duration
	// MaxBackoff is the longest backoff of a retried operation. Zero uses
	// DefaultMaxBackoff.
	MaxBackoff time.Duration
	// MaxAttempts is the attempts one operation makes. Zero uses
	// DefaultMaxAttempts.
	MaxAttempts int
	// CallTimeout is how long one attempt waits for Drive's answer. Zero uses
	// DefaultCallTimeout.
	CallTimeout time.Duration
}

// NewClient builds a client of the root folder.
func NewClient(conf Config) (*Client, error) {
	// Check the root folder and the chunk size.
	if conf.RootFolderID == "" {
		return nil, errors.New("google drive root folder id is empty")
	}
	chunk := conf.ChunkSize
	if chunk == 0 {
		chunk = DefaultChunkSize
	}
	if chunk <= 0 || chunk%ChunkUnit != 0 {
		return nil, errors.Errorf("google drive chunk size %d is not a positive multiple of %d", chunk, ChunkUnit)
	}

	// Fill in the defaults and cache the root folder.
	endpoint := strings.TrimSuffix(conf.Endpoint, "/")
	if endpoint == "" {
		endpoint = DefaultEndpoint
	}
	httpClient := conf.HTTPClient
	if httpClient == nil {
		httpClient = http.DefaultClient
	}
	c := &Client{
		http:         httpClient,
		token:        conf.Token,
		unauthorized: conf.Unauthorized,
		pacer:        pacerFor(conf.Credential),
		filesURL:     endpoint + "/drive/v3/files",
		uploadURL:    endpoint + "/upload/drive/v3/files",
		chunkSize:    chunk,
		minBackoff:   cmpOr(conf.MinBackoff, DefaultMinBackoff),
		maxBackoff:   cmpOr(conf.MaxBackoff, DefaultMaxBackoff),
		maxAttempts:  cmpOr(conf.MaxAttempts, DefaultMaxAttempts),
		callTimeout:  cmpOr(conf.CallTimeout, DefaultCallTimeout),
		folders:      map[string]*folder{"": {id: conf.RootFolderID}},
		lookups:      make(map[string]*folderLookup),
	}
	return c, nil
}

// cmpOr returns v when positive and def otherwise.
func cmpOr[T int | time.Duration](v, def T) T {
	if v > 0 {
		return v
	}
	return def
}

// splitKey splits a key into its folder path and file name.
func splitKey(key string) (dir, name string, err error) {
	// Refuse empty segments, which name no folder or file.
	if key == "" || slices.Contains(strings.Split(key, "/"), "") {
		return "", "", errors.Errorf("google drive key %q has an empty segment", key)
	}

	// Split at the last slash.
	dir, name = path.Split(key)
	return strings.TrimSuffix(dir, "/"), name, nil
}

// _ is a type assertion
var _ block_store_s3.ObjectStore = (*Client)(nil)
