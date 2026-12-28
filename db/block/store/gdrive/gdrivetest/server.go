// Package gdrivetest serves a fake Google Drive v3 API for tests of code that
// stores files in Drive: folder and file creation, multipart uploads,
// resumable upload sessions, listing by query with paging, and ranged media
// downloads. It records every call and injects faults into chosen calls.
package gdrivetest

import (
	"io"
	"maps"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/aperturerobotics/fastjson"
	"github.com/pkg/errors"
)

// FolderMimeType is the MIME type of a Drive folder.
const FolderMimeType = "application/vnd.google-apps.folder"

// ChunkUnit is the multiple every resumable chunk but the last must have.
const ChunkUnit = 256 << 10

// The kinds of call the server records.
const (
	// KindList is a files.list call.
	KindList = "list"
	// KindGet is a files.get call.
	KindGet = "get"
	// KindMedia is a files.get media download.
	KindMedia = "media"
	// KindCreate is a files.create call.
	KindCreate = "create"
	// KindMultipart is a multipart upload.
	KindMultipart = "multipart"
	// KindResumable is a resumable upload session start.
	KindResumable = "resumable"
	// KindChunk is a resumable upload chunk.
	KindChunk = "chunk"
	// KindStatus is a resumable upload status query.
	KindStatus = "status"
	// KindDelete is a files.delete call.
	KindDelete = "delete"
	// KindUpdate is a files.update call.
	KindUpdate = "update"
	// KindUnknown is a call of no other kind.
	KindUnknown = "unknown"
)

// Call is one request the server received.
type Call struct {
	// Kind classifies the request as one of the Kind constants.
	Kind string
	// Method is the request's method.
	Method string
	// Path is the request's URL path.
	Path string
	// Query is the request's URL query.
	Query url.Values
	// Range is the Range header of a media download.
	Range string
	// ContentRange is the Content-Range header of a resumable chunk.
	ContentRange string
	// Start is the first byte of a chunk, or -1 for a call that is not one.
	Start int64
	// Faulted is set when an injected fault answered the call.
	Faulted bool
}

// meta is the metadata a create or an upload carries.
type meta struct {
	name, mimeType string
	parents        []string
	appProperties  map[string]string
}

// session is one resumable upload session.
type session struct {
	meta    meta
	total   int64
	data    []byte
	corrupt bool
	// done is the file the completed session created.
	done *File
}

// rule is a fault waiting for its first matching call.
type rule struct {
	match func(Call) bool
	fault Fault
}

// New serves an empty Drive with one root folder until the test ends.
func New(t testing.TB) *Server {
	// Build the Drive with its root folder.
	t.Helper()
	s := &Server{
		files:    make(map[string]*File),
		sessions: make(map[string]*session),
		clock:    time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
		maxPage:  1000,
	}
	s.rootID = s.addLocked(&File{Name: "root", MimeType: FolderMimeType}).ID

	// Serve it on a loopback port.
	s.srv = httptest.NewServer(s)
	t.Cleanup(s.srv.Close)
	return s
}

// OfKind matches the calls of the kinds.
func OfKind(kinds ...string) func(Call) bool {
	return func(c Call) bool { return slices.Contains(kinds, c.Kind) }
}

// ChunkAt matches the resumable chunks that start at byte start.
func ChunkAt(start int64) func(Call) bool {
	return func(c Call) bool { return c.Kind == KindChunk && c.Start == start }
}

// hangUp closes the connection under w without an answer.
func hangUp(w http.ResponseWriter) {
	conn, _, err := w.(http.Hijacker).Hijack()
	if err == nil {
		_ = conn.Close()
	}
}

// classify finds the kind of a request and its chunk start.
func classify(r *http.Request) Call {
	// Copy the parts of the request a test asserts on.
	q := r.URL.Query()
	c := Call{Method: r.Method, Path: r.URL.Path, Query: q, Range: r.Header.Get("Range"), ContentRange: r.Header.Get("Content-Range"), Start: -1}

	// Name the call by its path, method and parameters.
	c.Kind = callKind(r.Method, r.URL.Path, q, c.ContentRange)

	// Note where a chunk starts.
	if c.Kind == KindChunk {
		if start, _, _, ok := parseContentRange(c.ContentRange); ok {
			c.Start = start
		}
	}
	return c
}

// callKind names a call by its method, path, parameters and Content-Range.
func callKind(method, p string, q url.Values, contentRange string) string {
	const files, upload = "/drive/v3/files", "/upload/drive/v3/files"
	item := strings.HasPrefix(p, files+"/")
	switch {
	case p == files && method == http.MethodGet:
		return KindList
	case p == files && method == http.MethodPost:
		return KindCreate
	case item && method == http.MethodGet && q.Get("alt") == "media":
		return KindMedia
	case item && method == http.MethodGet:
		return KindGet
	case item && method == http.MethodDelete:
		return KindDelete
	case item && method == http.MethodPatch:
		return KindUpdate
	case p == upload && method == http.MethodPost && q.Get("uploadType") == "multipart":
		return KindMultipart
	case p == upload && method == http.MethodPost && q.Get("uploadType") == "resumable":
		return KindResumable
	case p == upload && method == http.MethodPut && q.Get("upload_id") != "" && strings.HasPrefix(contentRange, "bytes */"):
		return KindStatus
	case p == upload && method == http.MethodPut && q.Get("upload_id") != "":
		return KindChunk
	}
	return KindUnknown
}

// fileValue renders a stored file as its resource.
func fileValue(a *fastjson.Arena, f *File) *fastjson.Value {
	// Set the identity, type, creation and parents.
	o := a.NewObject()
	o.Set("id", a.NewString(f.ID))
	o.Set("name", a.NewString(f.Name))
	o.Set("mimeType", a.NewString(f.MimeType))
	o.Set("createdTime", a.NewString(f.Created.Format(time.RFC3339Nano)))
	parents := a.NewArray()
	for i, id := range f.Parents {
		parents.SetArrayItem(i, a.NewString(id))
	}
	o.Set("parents", parents)

	// Set a file's size and checksum, which a folder lacks.
	if f.MimeType != FolderMimeType {
		o.Set("size", a.NewString(strconv.Itoa(len(f.Data))))
		o.Set("md5Checksum", a.NewString(f.MD5()))
	}

	// Set the appProperties.
	if f.AppProperties != nil {
		props := a.NewObject()
		for _, k := range slices.Sorted(maps.Keys(f.AppProperties)) {
			props.Set(k, a.NewString(f.AppProperties[k]))
		}
		o.Set("appProperties", props)
	}
	return o
}

// writeFile answers with a stored file's resource.
func writeFile(w http.ResponseWriter, status int, f File) {
	var a fastjson.Arena
	writeValue(w, status, fileValue(&a, &f))
}

// parseQuery compiles a files.list q of clauses joined by "and": 'id' in
// parents, trashed=bool, and name or mimeType compared with = or != to a
// quoted string. The id "root" names the root folder rootID.
func parseQuery(q, rootID string) (func(*File) bool, error) {
	// Parse each clause into a test.
	var tests []func(*File) bool
	rest := strings.TrimSpace(q)
	for rest != "" {
		test, tail, err := parseClause(rest, rootID)
		if err != nil {
			return nil, err
		}
		tests = append(tests, test)
		rest = strings.TrimSpace(tail)
		if rest != "" {
			var ok bool
			if rest, ok = strings.CutPrefix(rest, "and "); !ok {
				return nil, errors.Errorf("want and at %q", rest)
			}
		}
	}

	// Match a file that passes every test.
	return func(f *File) bool {
		for _, test := range tests {
			if !test(f) {
				return false
			}
		}
		return true
	}, nil
}

// parseClause parses the clause at the start of q and returns its test and
// the text after it. The parent id "root" names the root folder rootID.
func parseClause(q, rootID string) (func(*File) bool, string, error) {
	// Parse a parent clause: a quoted ID, then "in parents".
	if strings.HasPrefix(q, "'") {
		id, tail, err := parseString(q)
		if err != nil {
			return nil, "", err
		}
		if id == "root" {
			id = rootID
		}
		tail, ok := strings.CutPrefix(strings.TrimSpace(tail), "in parents")
		if !ok {
			return nil, "", errors.Errorf("want in parents at %q", tail)
		}
		return func(f *File) bool { return slices.Contains(f.Parents, id) }, tail, nil
	}

	// Parse the field and its operator.
	field, tail, _ := strings.Cut(q, " ")
	op := ""
	if i := strings.IndexAny(field, "!="); i > 0 {
		field, tail = field[:i], q[i:]
	}
	tail = strings.TrimSpace(tail)
	for _, o := range []string{"!=", "="} {
		if t, ok := strings.CutPrefix(tail, o); ok {
			op, tail = o, strings.TrimSpace(t)
			break
		}
	}
	if op == "" {
		return nil, "", errors.Errorf("want an operator at %q", tail)
	}

	// Compare trashed to a bool.
	if field == "trashed" {
		val, after, _ := strings.Cut(tail, " ")
		want, err := strconv.ParseBool(val)
		if err != nil {
			return nil, "", err
		}
		return func(f *File) bool { return (f.Trashed == want) == (op == "=") }, after, nil
	}

	// Compare name or mimeType to a string.
	val, tail, err := parseString(tail)
	if err != nil {
		return nil, "", err
	}
	get, ok := map[string]func(*File) string{
		"name":     func(f *File) string { return f.Name },
		"mimeType": func(f *File) string { return f.MimeType },
	}[field]
	if !ok {
		return nil, "", errors.Errorf("unsupported field %q", field)
	}
	return func(f *File) bool { return (get(f) == val) == (op == "=") }, tail, nil
}

// parseString parses the quoted string at the start of q, with \' and \\
// escapes, and returns it and the text after it.
func parseString(q string) (string, string, error) {
	// Require the opening quote.
	if !strings.HasPrefix(q, "'") {
		return "", "", errors.Errorf("want a quoted string at %q", q)
	}

	// Read up to the closing quote, unescaping.
	var b strings.Builder
	for i := 1; i < len(q); i++ {
		switch c := q[i]; {
		case c == '\\' && i+1 < len(q):
			i++
			b.WriteByte(q[i])
		case c == '\'':
			return b.String(), q[i+1:], nil
		default:
			b.WriteByte(c)
		}
	}
	return "", "", errors.Errorf("unterminated string in %q", q)
}

// atoiOr parses v as an int, or returns def.
func atoiOr(v string, def int) int {
	n, err := strconv.Atoi(v)
	if err != nil {
		return def
	}
	return n
}

// serveRange answers a "bytes=first-last" Range of data, clamped to its end.
func serveRange(w http.ResponseWriter, rng string, data []byte) {
	// Parse the range.
	spec, ok := strings.CutPrefix(rng, "bytes=")
	a, b, ok2 := strings.Cut(spec, "-")
	first, err1 := strconv.ParseInt(a, 10, 64)
	last, err2 := strconv.ParseInt(b, 10, 64)
	if !ok || !ok2 || err1 != nil || err2 != nil || first > last {
		writeError(w, http.StatusBadRequest, "badRange", "bad range "+rng)
		return
	}

	// Refuse a range past the end and clamp the rest.
	if first >= int64(len(data)) {
		writeError(w, http.StatusRequestedRangeNotSatisfiable, "requestedRangeNotSatisfiable", "range past the end")
		return
	}
	last = min(last, int64(len(data))-1)

	// Serve the bytes as partial content.
	w.Header().Set("Content-Range", "bytes "+strconv.FormatInt(first, 10)+"-"+strconv.FormatInt(last, 10)+"/"+strconv.Itoa(len(data)))
	w.WriteHeader(http.StatusPartialContent)
	_, _ = w.Write(data[first : last+1])
}

// parseMeta reads the metadata of a create or an upload.
func parseMeta(data []byte) (meta, error) {
	// Parse the resource.
	var p fastjson.Parser
	v, err := p.ParseBytes(data)
	if err != nil {
		return meta{}, err
	}

	// Read its name, type, parents and appProperties.
	m := meta{name: string(v.GetStringBytes("name")), mimeType: string(v.GetStringBytes("mimeType"))}
	for _, id := range v.GetArray("parents") {
		m.parents = append(m.parents, string(id.GetStringBytes()))
	}
	if props := v.GetObject("appProperties"); props != nil {
		m.appProperties = make(map[string]string)
		props.Visit(func(k []byte, pv *fastjson.Value) {
			m.appProperties[string(k)] = string(pv.GetStringBytes())
		})
	}
	return m, nil
}

// readMeta reads and parses a request body of metadata, answering a bad one.
func readMeta(w http.ResponseWriter, r *http.Request) (meta, bool) {
	// Read the body.
	data, err := io.ReadAll(r.Body)
	if err == nil {
		var m meta
		if m, err = parseMeta(data); err == nil {
			return m, true
		}
	}

	// Answer a body that is no resource.
	writeError(w, http.StatusBadRequest, "parseError", err.Error())
	return meta{}, false
}

// readParts reads the two parts of a multipart/related body.
func readParts(r *http.Request) ([][]byte, error) {
	// Open the body's parts by their boundary.
	mt, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mt != "multipart/related" {
		return nil, errors.New("want multipart/related")
	}
	mr := multipart.NewReader(r.Body, params["boundary"])

	// Read the metadata and the media.
	var parts [][]byte
	for range 2 {
		part, err := mr.NextPart()
		if err != nil {
			return nil, errors.Wrap(err, "missing part")
		}
		body, err := io.ReadAll(part)
		if err != nil {
			return nil, err
		}
		parts = append(parts, body)
	}
	return parts, nil
}

// parseContentRange parses "bytes first-last/total".
func parseContentRange(v string) (first, last, total int64, ok bool) {
	// Split the range and the total.
	spec, ok := strings.CutPrefix(v, "bytes ")
	rng, tot, ok2 := strings.Cut(spec, "/")
	a, b, ok3 := strings.Cut(rng, "-")
	if !ok || !ok2 || !ok3 {
		return 0, 0, 0, false
	}

	// Parse the three numbers.
	var err1, err2, err3 error
	first, err1 = strconv.ParseInt(a, 10, 64)
	last, err2 = strconv.ParseInt(b, 10, 64)
	total, err3 = strconv.ParseInt(tot, 10, 64)
	return first, last, total, err1 == nil && err2 == nil && err3 == nil && first <= last
}

// writeValue writes v as the JSON answer.
func writeValue(w http.ResponseWriter, status int, v *fastjson.Value) {
	w.Header().Set("Content-Type", "application/json; charset=UTF-8")
	w.WriteHeader(status)
	_, _ = w.Write(v.MarshalTo(nil))
}

// writeError writes a Drive error body.
func writeError(w http.ResponseWriter, status int, reason, message string) {
	// Build the error item.
	var a fastjson.Arena
	item := a.NewObject()
	item.Set("domain", a.NewString("global"))
	item.Set("reason", a.NewString(reason))
	item.Set("message", a.NewString(message))

	// Wrap it in the error envelope.
	items := a.NewArray()
	items.SetArrayItem(0, item)
	e := a.NewObject()
	e.Set("code", a.NewNumberInt(status))
	e.Set("message", a.NewString(message))
	e.Set("errors", items)

	// Answer with the body.
	body := a.NewObject()
	body.Set("error", e)
	writeValue(w, status, body)
}
