package block_store_gdrive

import (
	"bytes"
	"context"
	"crypto/md5" //nolint:gosec // Drive reports each file's MD5, which the client checks.
	"crypto/sha256"
	"encoding/hex"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"net/url"
	"strconv"
	"strings"

	"github.com/pkg/errors"
	block_store_s3 "github.com/s4wave/spacewave/db/block/store/s3"
)

// upload is one object being written.
type upload struct {
	fld  *folder
	key  string
	data []byte
	// meta is the file's metadata: name, parent, type and appProperties.
	meta *driveFile
	// md5 is the hex MD5 of data.
	md5 string
}

// PutObject uploads the object as a new file of its key's folder. Up to one
// chunk goes in one multipart request, a larger object through a resumable
// session. A key whose cached file already holds the same bytes is not
// uploaded again.
func (c *Client) PutObject(ctx context.Context, bucket, key string, data []byte, contentType string) error {
	// Resolve the key's folder, creating the missing folders.
	dir, name, err := splitKey(key)
	if err != nil {
		return err
	}
	fld, err := c.resolveFolder(ctx, dir, true)
	if err != nil {
		return errors.Wrapf(err, "put %s", key)
	}

	// Describe the file with its key, size and digests.
	sumMD5, sumSHA := md5.Sum(data), sha256.Sum256(data) //nolint:gosec // Drive checks uploads by MD5 (https://developers.google.com/workspace/drive/api/reference/rest/v3/files).
	if contentType == "" {
		contentType = "application/octet-stream"
	}
	up := &upload{fld: fld, key: key, data: data, md5: hex.EncodeToString(sumMD5[:])}
	up.meta = &driveFile{Name: name, MimeType: contentType, Parents: []string{fld.id}, AppProperties: map[string]string{
		propKey:    key,
		propSize:   strconv.Itoa(len(data)),
		propMD5:    up.md5,
		propSHA256: hex.EncodeToString(sumSHA[:]),
	}}

	// Skip the upload when the key's known file holds the same bytes.
	c.mtx.Lock()
	known := pick(key, fld.files[name])
	c.mtx.Unlock()
	if known != nil && known.MD5Checksum == up.md5 && known.size() == int64(len(data)) {
		return nil
	}

	// Upload in one request or in resumable chunks by size.
	if len(data) <= c.chunkSize {
		err = c.uploadMultipart(ctx, up)
	} else {
		err = c.uploadResumable(ctx, up)
	}
	return errors.Wrapf(err, "put %s", key)
}

// finish checks the MD5 Drive computed of an uploaded file against the data
// and caches the file. A mismatched file stays in Drive, where resolution
// ignores it, and the upload is retried.
func (c *Client) finish(up *upload, f *driveFile) error {
	f.Name = up.meta.Name
	c.addFile(up.fld, f)
	if f.MD5Checksum != up.md5 || f.size() != int64(len(up.data)) {
		return errors.Wrapf(ErrChecksumMismatch, "md5 %s, want %s", f.MD5Checksum, up.md5)
	}
	return nil
}

// landed looks for a valid file of the upload's bytes, which an upload whose
// reply was lost may have created.
func (c *Client) landed(ctx context.Context, up *upload) (bool, error) {
	f, err := c.queryFile(ctx, up.fld, up.key, up.meta.Name)
	return f != nil && f.MD5Checksum == up.md5, err
}

// uploadMultipart sends the metadata and data in one multipart request, and
// after a lost reply looks for the file before sending again.
func (c *Client) uploadMultipart(ctx context.Context, up *upload) error {
	// Encode the related parts once for every attempt.
	body, ctype, err := multipartBody(up)
	if err != nil {
		return err
	}

	// Send it until a file of the data is known to exist.
	ambiguous := false
	return c.retry(ctx, func() error {
		// Look for the file an unanswered upload may have made.
		if ambiguous {
			if ok, err := c.landed(ctx, up); ok || err != nil {
				return err
			}
		}

		// Upload, noting whether a failure left its effect unknown.
		f, err := c.sendMultipart(ctx, body, ctype)
		if err != nil {
			ambiguous = errors.As(err, new(*transportError))
			return err
		}
		return c.finish(up, f)
	})
}

// multipartBody encodes the metadata part and the media part of an upload
// and returns the body with its content type.
func multipartBody(up *upload) ([]byte, string, error) {
	// Write the metadata part, then the media part.
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	for _, part := range []struct {
		ctype string
		data  []byte
	}{{"application/json; charset=UTF-8", up.meta.marshal()}, {up.meta.MimeType, up.data}} {
		w, err := mw.CreatePart(textproto.MIMEHeader{"Content-Type": {part.ctype}})
		if err == nil {
			_, err = w.Write(part.data)
		}
		if err != nil {
			return nil, "", err
		}
	}
	if err := mw.Close(); err != nil {
		return nil, "", err
	}
	return body.Bytes(), "multipart/related; boundary=" + mw.Boundary(), nil
}

// sendMultipart sends one multipart upload and returns the created file.
func (c *Client) sendMultipart(ctx context.Context, body []byte, ctype string) (*driveFile, error) {
	// Build the upload request.
	target := c.uploadURL + "?uploadType=multipart&supportsAllDrives=true&fields=" + url.QueryEscape(fileFields)
	req, err := http.NewRequest(http.MethodPost, target, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", ctype)

	// Send it and read the created file.
	resp, err := c.send(ctx, true, req)
	if err != nil {
		return nil, err
	}
	return c.decodeFile(ctx, resp)
}

// resumable is the state of a resumable upload: its session URI and the
// bytes the session confirmed.
type resumable struct {
	// uri is the session URI, empty before a session opens or after the
	// server forgot it.
	uri string
	// off is the count of bytes the session confirmed.
	off int64
	// unsure is set after a chunk failed, so the session's offset is asked
	// before the next chunk.
	unsure bool
}

// uploadResumable sends the data through a resumable session in chunks. A
// failed chunk resumes from the offset the session confirms; a session the
// server forgot restarts the upload from byte 0. Retries back off, and the
// attempt count resets when the session confirms more bytes.
func (c *Client) uploadResumable(ctx context.Context, up *upload) error {
	st := &resumable{}
	b := &backoff{c: c}
	for {
		// Run the upload from the current state until it ends or fails.
		before := st.off
		done, err := c.resumeUpload(ctx, up, st)
		if done && err == nil {
			return nil
		}

		// Count a failure against the budget, unless bytes were confirmed.
		if st.off > before {
			b.attempt = 0
		}
		if err := b.wait(ctx, err); err != nil {
			return err
		}
	}
}

// resumeUpload opens a session when needed, asks a session in doubt for its
// offset, and sends chunks from there. It reports whether the file is done.
func (c *Client) resumeUpload(ctx context.Context, up *upload, st *resumable) (bool, error) {
	// Open a session from byte 0 when there is none.
	if st.uri == "" {
		uri, err := c.startSession(ctx, up)
		if err != nil {
			return false, err
		}
		*st = resumable{uri: uri}
	}

	// Ask a session in doubt how many bytes it holds.
	var file *driveFile
	if st.unsure {
		f, off, err := c.putChunk(ctx, up, st.uri, -1)
		if err != nil {
			return false, c.chunkFailed(st, err)
		}
		file, st.off, st.unsure = f, off, false
	}

	// Send the chunks from the confirmed offset until the file is created.
	for file == nil {
		f, off, err := c.putChunk(ctx, up, st.uri, st.off)
		if err != nil {
			return false, c.chunkFailed(st, err)
		}
		file, st.off = f, off
	}

	// Check the created file; a bad one restarts in a new session.
	if err := c.finish(up, file); err != nil {
		*st = resumable{}
		return false, err
	}
	return true, nil
}

// chunkFailed updates the state after a failed session call: a forgotten
// session restarts from byte 0, any other failure leaves the offset in
// doubt.
func (c *Client) chunkFailed(st *resumable, err error) error {
	if errors.Is(err, block_store_s3.ErrNotFound) {
		*st = resumable{}
		return errors.Wrap(errSessionGone, err.Error())
	}
	st.unsure = true
	return err
}

// startSession opens a resumable session for the upload and returns its URI.
func (c *Client) startSession(ctx context.Context, up *upload) (string, error) {
	// Build the session request from the file's metadata.
	req, err := http.NewRequest(http.MethodPost, c.uploadURL+"?uploadType=resumable&supportsAllDrives=true&fields="+url.QueryEscape(fileFields), bytes.NewReader(up.meta.marshal()))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json; charset=UTF-8")
	req.Header.Set("X-Upload-Content-Type", up.meta.MimeType)
	req.Header.Set("X-Upload-Content-Length", strconv.Itoa(len(up.data)))

	// Open the session, which holds nothing visible until it completes.
	resp, err := c.send(ctx, true, req)
	if err != nil {
		return "", err
	}
	_ = resp.Body.Close()
	uri := resp.Header.Get("Location")
	if uri == "" {
		return "", errors.New("google drive opened an upload session without a location")
	}
	return uri, nil
}

// putChunk sends the chunk at off to the session, or with off -1 asks the
// session's status. It returns the created file once the session completes,
// or else the confirmed offset.
func (c *Client) putChunk(ctx context.Context, up *upload, uri string, off int64) (*driveFile, int64, error) {
	// Select the chunk's bytes and range, or an empty status query.
	total := int64(len(up.data))
	var body []byte
	contentRange := "bytes */" + strconv.FormatInt(total, 10)
	if off >= 0 {
		end := min(off+int64(c.chunkSize), total)
		body = up.data[off:end]
		contentRange = "bytes " + strconv.FormatInt(off, 10) + "-" + strconv.FormatInt(end-1, 10) + "/" + strconv.FormatInt(total, 10)
	}

	// Build the request on the session URI.
	req, err := http.NewRequest(http.MethodPut, uri, bytes.NewReader(body))
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Content-Range", contentRange)

	// Send it; a created file ends the session.
	resp, err := c.send(ctx, true, req)
	if err != nil {
		return nil, 0, err
	}
	if resp.StatusCode == http.StatusOK || resp.StatusCode == http.StatusCreated {
		f, err := c.decodeFile(ctx, resp)
		return f, total, err
	}
	_ = resp.Body.Close()

	// Read the confirmed offset from an incomplete session's answer.
	if resp.StatusCode != http.StatusPermanentRedirect {
		return nil, 0, errors.Errorf("google drive answered a chunk with %d", resp.StatusCode)
	}
	rng := resp.Header.Get("Range")
	if rng == "" {
		return nil, 0, nil
	}
	spec, ok := strings.CutPrefix(rng, "bytes=0-")
	last, err := strconv.ParseInt(spec, 10, 64)
	if !ok || err != nil || last+1 > total {
		return nil, 0, errors.Errorf("google drive confirmed a bad range %q", rng)
	}
	return nil, last + 1, nil
}
