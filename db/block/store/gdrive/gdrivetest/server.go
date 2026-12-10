// Package gdrivetest serves a fake Google Drive v3 API for tests of code that
// stores files in Drive: folder and file creation, multipart uploads,
// resumable upload sessions, listing by query with paging, and ranged media
// downloads. It records every call and injects faults into chosen calls.
package gdrivetest

import (
	"crypto/md5" //nolint:gosec // Drive reports each file's MD5 as md5Checksum.
	"encoding/hex"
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
	"sync"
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
	KindList      = "list"
	KindGet       = "get"
	KindMedia     = "media"
	KindCreate    = "create"
	KindMultipart = "multipart"
	KindResumable = "resumable"
	KindChunk     = "chunk"
	KindStatus    = "status"
	KindDelete    = "delete"
	KindUpdate    = "update"
	KindUnknown   = "unknown"
)

// Call is one request the server received.
type Call struct {
	// Kind classifies the request as one of the Kind constants.
	Kind string
	// Method and Path are the request's method and URL path.
	Method, Path string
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

// Fault is an injected answer to one call.
type Fault struct {
	// Status answers the call with this error status and a Drive error body.
	Status int
	// Reason and Message fill the error body.
	Reason, Message string
	// RetryAfter sets the Retry-After header of the error answer.
	RetryAfter string
	// Drop closes the connection instead of answering.
	Drop bool
	// DropAfter is how many bytes of the request body are read before a drop
	// that is not AfterCommit. A chunk keeps the bytes read, rounded down to
	// ChunkUnit, as Drive does.
	DropAfter int
	// AfterCommit serves the call in full before dropping, so its effect
	// stands and only the reply is lost.
	AfterCommit bool
	// Corrupt stores an upload's data with its last byte changed.
	Corrupt bool
	// Hook runs when the fault is taken, before the answer.
	Hook func()
}

// File is a stored file or folder.
type File struct {
	ID, Name, MimeType string
	Parents            []string
	Data               []byte
	AppProperties      map[string]string
	Created            time.Time
	Trashed            bool
}

// MD5 returns the hex MD5 of the file's data.
func (f *File) MD5() string {
	sum := md5.Sum(f.Data) //nolint:gosec // Drive reports each file's MD5 as md5Checksum.
	return hex.EncodeToString(sum[:])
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

// Server is an in-memory Drive v3 API.
type Server struct {
	// mtx guards the fields below.
	mtx      sync.Mutex
	files    map[string]*File
	sessions map[string]*session
	ids      int
	clock    time.Time
	calls    []Call
	rules    []*rule
	rootID   string
	maxPage  int
	srv      *httptest.Server
	// bearer, when set, accepts the bearer tokens the calls may carry.
	bearer func(string) bool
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

// URL returns the API base URL, standing in for https://www.googleapis.com.
func (s *Server) URL() string {
	return s.srv.URL
}

// HTTPClient returns a client for the server.
func (s *Server) HTTPClient() *http.Client {
	return s.srv.Client()
}

// RootID returns the ID of the root folder.
func (s *Server) RootID() string {
	return s.rootID
}

// SetMaxPageSize caps the files a listing page returns.
func (s *Server) SetMaxPageSize(n int) {
	s.mtx.Lock()
	s.maxPage = n
	s.mtx.Unlock()
}

// RequireBearer answers every later call whose bearer token valid refuses
// with a 401 authError, as Drive answers an expired or revoked token.
func (s *Server) RequireBearer(valid func(string) bool) {
	s.mtx.Lock()
	s.bearer = valid
	s.mtx.Unlock()
}

// Inject answers the next calls match accepts with faults, one fault per
// call, in order.
func (s *Server) Inject(match func(Call) bool, faults ...Fault) {
	s.mtx.Lock()
	defer s.mtx.Unlock()
	for _, f := range faults {
		s.rules = append(s.rules, &rule{match: match, fault: f})
	}
}

// PendingFaults returns the injected faults no call has taken yet.
func (s *Server) PendingFaults() int {
	s.mtx.Lock()
	defer s.mtx.Unlock()
	return len(s.rules)
}

// OfKind matches the calls of the kinds.
func OfKind(kinds ...string) func(Call) bool {
	return func(c Call) bool { return slices.Contains(kinds, c.Kind) }
}

// ChunkAt matches the resumable chunks that start at byte start.
func ChunkAt(start int64) func(Call) bool {
	return func(c Call) bool { return c.Kind == KindChunk && c.Start == start }
}

// Calls returns the calls received so far.
func (s *Server) Calls() []Call {
	s.mtx.Lock()
	defer s.mtx.Unlock()
	return slices.Clone(s.calls)
}

// Count returns the number of calls received of the kinds.
func (s *Server) Count(kinds ...string) int {
	// Copy the calls under the lock.
	calls := s.Calls()

	// Count those of the kinds.
	n := 0
	for _, c := range calls {
		if slices.Contains(kinds, c.Kind) {
			n++
		}
	}
	return n
}

// ResetCalls forgets the recorded calls.
func (s *Server) ResetCalls() {
	s.mtx.Lock()
	s.calls = nil
	s.mtx.Unlock()
}

// Lookup returns the untrashed files at the slash path below the root, a
// path segment per folder, oldest first.
func (s *Server) Lookup(p string) []File {
	// Walk the folders of the path from the root.
	s.mtx.Lock()
	defer s.mtx.Unlock()
	parents := []string{s.rootID}
	segs := strings.Split(p, "/")
	for _, seg := range segs[:len(segs)-1] {
		parents = s.childIDsLocked(parents, seg, true)
	}

	// Collect the files named by the last segment.
	var found []File
	for _, id := range s.childIDsLocked(parents, segs[len(segs)-1], false) {
		found = append(found, *s.files[id])
	}
	return found
}

// childIDsLocked returns the IDs of the untrashed children named name of any
// of the parents, oldest first, only folders when folders is set.
func (s *Server) childIDsLocked(parents []string, name string, folders bool) []string {
	var ids []string
	for _, f := range s.sortedLocked() {
		inParent := slices.ContainsFunc(f.Parents, func(id string) bool { return slices.Contains(parents, id) })
		if inParent && !f.Trashed && f.Name == name && (!folders || f.MimeType == FolderMimeType) {
			ids = append(ids, f.ID)
		}
	}
	return ids
}

// AddFile stores a file as an upload would, without a call, and returns its
// ID.
func (s *Server) AddFile(parentID, name string, data []byte, appProperties map[string]string) string {
	s.mtx.Lock()
	defer s.mtx.Unlock()
	return s.addLocked(&File{Name: name, MimeType: "application/octet-stream", Parents: []string{parentID}, Data: data, AppProperties: appProperties}).ID
}

// OpenSessions returns the resumable sessions not completed.
func (s *Server) OpenSessions() int {
	// Count the sessions without a file.
	s.mtx.Lock()
	defer s.mtx.Unlock()
	n := 0
	for _, ss := range s.sessions {
		if ss.done == nil {
			n++
		}
	}
	return n
}

// addLocked stores f under a new ID and creation time.
func (s *Server) addLocked(f *File) *File {
	// Assign the next ID and a creation time one tick later.
	s.ids++
	s.clock = s.clock.Add(time.Millisecond)
	f.ID = "id" + strconv.Itoa(1000000+s.ids)
	f.Created = s.clock
	s.files[f.ID] = f
	return f
}

// sortedLocked returns the files by name, then creation.
func (s *Server) sortedLocked() []*File {
	return slices.SortedFunc(maps.Values(s.files), func(a, b *File) int {
		if c := strings.Compare(a.Name, b.Name); c != 0 {
			return c
		}
		return a.Created.Compare(b.Created)
	})
}

// ServeHTTP records the call, applies a matching fault and serves it.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// Record the call and take the first fault that matches it.
	call := classify(r)
	fault := s.record(&call)
	if fault != nil && fault.Hook != nil {
		fault.Hook()
	}

	// Refuse a call without a valid bearer token when one is required.
	s.mtx.Lock()
	bearer := s.bearer
	s.mtx.Unlock()
	if bearer != nil && !bearer(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")) {
		writeError(w, http.StatusUnauthorized, "authError", "Invalid Credentials")
		return
	}

	// Answer a status fault with its error.
	if fault != nil && fault.Status != 0 {
		s.answerFault(w, r, call, fault)
		return
	}

	// Drop the connection partway through the request body.
	if fault != nil && fault.Drop && !fault.AfterCommit {
		s.dropMidBody(w, r, call, fault.DropAfter)
		return
	}

	// Serve the call, losing the reply when the fault drops it afterwards.
	if fault != nil && fault.Drop {
		s.serve(httptest.NewRecorder(), r, call, fault)
		hangUp(w)
		return
	}
	s.serve(w, r, call, fault)
}

// record appends the call and removes and returns the first fault that
// matches it.
func (s *Server) record(call *Call) *Fault {
	// Take the first matching fault and log the call.
	s.mtx.Lock()
	defer s.mtx.Unlock()
	var fault *Fault
	for i, rl := range s.rules {
		if rl.match(*call) {
			fault = &rl.fault
			s.rules = slices.Delete(s.rules, i, i+1)
			break
		}
	}
	call.Faulted = fault != nil
	s.calls = append(s.calls, *call)
	return fault
}

// answerFault writes a fault's error status, ending a session it refuses.
func (s *Server) answerFault(w http.ResponseWriter, r *http.Request, call Call, fault *Fault) {
	if fault.Status == http.StatusNotFound && (call.Kind == KindChunk || call.Kind == KindStatus) {
		s.mtx.Lock()
		delete(s.sessions, r.URL.Query().Get("upload_id"))
		s.mtx.Unlock()
	}
	if fault.RetryAfter != "" {
		w.Header().Set("Retry-After", fault.RetryAfter)
	}
	writeError(w, fault.Status, fault.Reason, fault.Message)
}

// dropMidBody reads n bytes of the body, keeps a chunk's whole units, and
// closes the connection.
func (s *Server) dropMidBody(w http.ResponseWriter, r *http.Request, call Call, n int) {
	// Read the part of the body that arrives before the drop.
	got, _ := io.ReadAll(io.LimitReader(r.Body, int64(n)))

	// Keep a chunk's received units in its session.
	if call.Kind == KindChunk {
		s.mtx.Lock()
		ss := s.sessions[r.URL.Query().Get("upload_id")]
		if ss != nil && ss.done == nil && call.Start == int64(len(ss.data)) {
			keep := len(got) / ChunkUnit * ChunkUnit
			ss.data = append(ss.data, got[:keep]...)
		}
		s.mtx.Unlock()
	}

	// Close the connection without an answer.
	hangUp(w)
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

// serve answers a call that no fault stopped.
func (s *Server) serve(w http.ResponseWriter, r *http.Request, call Call, fault *Fault) {
	corrupt := fault != nil && fault.Corrupt
	switch call.Kind {
	case KindList:
		s.serveList(w, r)
	case KindGet, KindMedia:
		s.serveGet(w, r, call)
	case KindCreate:
		s.serveCreate(w, r)
	case KindMultipart:
		s.serveMultipart(w, r, corrupt)
	case KindResumable:
		s.serveResumable(w, r, corrupt)
	case KindChunk, KindStatus:
		s.serveChunk(w, r, call)
	case KindDelete:
		s.serveDelete(w, r)
	default:
		writeError(w, http.StatusBadRequest, "badRequest", "unsupported call "+r.Method+" "+r.URL.String())
	}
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

// serveList answers files.list for the query, one page at a time.
func (s *Server) serveList(w http.ResponseWriter, r *http.Request) {
	// Parse the query the listing filters by.
	q := r.URL.Query()
	match, err := parseQuery(q.Get("q"), s.rootID)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalidQuery", err.Error())
		return
	}

	// Select the matching files and the page size.
	s.mtx.Lock()
	size := min(max(atoiOr(q.Get("pageSize"), 100), 1), s.maxPage)
	var matched []File
	for _, f := range s.sortedLocked() {
		if match(f) {
			matched = append(matched, *f)
		}
	}
	s.mtx.Unlock()

	// Render the page the token starts.
	start := min(atoiOr(q.Get("pageToken"), 0), len(matched))
	end := min(start+size, len(matched))
	var a fastjson.Arena
	page, files := a.NewObject(), a.NewArray()
	for i := range matched[start:end] {
		files.SetArrayItem(i, fileValue(&a, &matched[start+i]))
	}
	page.Set("files", files)
	if end < len(matched) {
		page.Set("nextPageToken", a.NewString(strconv.Itoa(end)))
	}
	writeValue(w, http.StatusOK, page)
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

// serveGet answers files.get with the metadata or a range of the media.
func (s *Server) serveGet(w http.ResponseWriter, r *http.Request, call Call) {
	// Find the untrashed file.
	id := strings.TrimPrefix(r.URL.Path, "/drive/v3/files/")
	s.mtx.Lock()
	if id == "root" {
		id = s.rootID
	}
	f, ok := s.files[id]
	var file File
	if ok && !f.Trashed {
		file = *f
	}
	s.mtx.Unlock()

	// Answer a missing file, the metadata, or the whole media.
	switch {
	case file.ID == "":
		writeError(w, http.StatusNotFound, "notFound", "File not found: "+id+".")
	case call.Kind == KindGet:
		writeFile(w, http.StatusOK, file)
	case call.Range == "":
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(file.Data)
	default:
		serveRange(w, call.Range, file.Data)
	}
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

// serveCreate answers a metadata-only files.create, as for a folder.
func (s *Server) serveCreate(w http.ResponseWriter, r *http.Request) {
	// Decode the metadata of the new file.
	m, ok := readMeta(w, r)
	if !ok {
		return
	}

	// Store the file, under the root folder for the parent id "root".
	s.mtx.Lock()
	for i, id := range m.parents {
		if id == "root" {
			m.parents[i] = s.rootID
		}
	}
	f := *s.addLocked(&File{Name: m.name, MimeType: m.mimeType, Parents: m.parents, AppProperties: m.appProperties})
	s.mtx.Unlock()
	writeFile(w, http.StatusOK, f)
}

// serveMultipart answers a multipart upload: metadata, then the media.
func (s *Server) serveMultipart(w http.ResponseWriter, r *http.Request, corrupt bool) {
	// Read the related parts of the body.
	parts, err := readParts(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, "badContent", err.Error())
		return
	}

	// Decode the metadata part.
	m, err := parseMeta(parts[0])
	if err != nil {
		writeError(w, http.StatusBadRequest, "parseError", err.Error())
		return
	}

	// Store the uploaded file.
	writeFile(w, http.StatusOK, s.storeUpload(m, parts[1], corrupt))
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

// storeUpload stores an upload's file and returns a copy of it.
func (s *Server) storeUpload(m meta, data []byte, corrupt bool) File {
	// Change the last byte of a corrupt upload.
	data = slices.Clone(data)
	if corrupt && len(data) != 0 {
		data[len(data)-1] ^= 0xff
	}

	// Store the file under its type, or a generic one.
	mimeType := m.mimeType
	if mimeType == "" {
		mimeType = "application/octet-stream"
	}
	s.mtx.Lock()
	defer s.mtx.Unlock()
	return *s.addLocked(&File{Name: m.name, MimeType: mimeType, Parents: m.parents, Data: data, AppProperties: m.appProperties})
}

// serveResumable opens a resumable upload session.
func (s *Server) serveResumable(w http.ResponseWriter, r *http.Request, corrupt bool) {
	// Decode the metadata and the announced length.
	m, ok := readMeta(w, r)
	if !ok {
		return
	}
	total, err := strconv.ParseInt(r.Header.Get("X-Upload-Content-Length"), 10, 64)
	if err != nil {
		writeError(w, http.StatusBadRequest, "badContent", "missing X-Upload-Content-Length")
		return
	}

	// Open the session and point the client at it.
	s.mtx.Lock()
	s.ids++
	id := "session" + strconv.Itoa(s.ids)
	s.sessions[id] = &session{meta: m, total: total, corrupt: corrupt}
	s.mtx.Unlock()
	w.Header().Set("Location", s.srv.URL+"/upload/drive/v3/files?uploadType=resumable&upload_id="+id)
	w.WriteHeader(http.StatusOK)
}

// serveChunk takes a chunk of a resumable session, or reports its status.
func (s *Server) serveChunk(w http.ResponseWriter, r *http.Request, call Call) {
	// Read the chunk outside the lock.
	body, err := io.ReadAll(r.Body)
	if err != nil {
		return
	}

	// Answer a gone session, a completed one, or a bad chunk.
	s.mtx.Lock()
	ss := s.sessions[r.URL.Query().Get("upload_id")]
	status, done, err := s.takeChunkLocked(ss, call, body)
	held := 0
	if ss != nil {
		held = len(ss.data)
	}
	s.mtx.Unlock()
	switch {
	case err != nil:
		writeError(w, status, "badRequest", err.Error())
		return
	case done != nil:
		writeFile(w, http.StatusOK, *done)
		return
	}

	// Report the confirmed bytes of an incomplete session.
	if int64(held) < ss.total {
		if held != 0 {
			w.Header().Set("Range", "bytes=0-"+strconv.Itoa(held-1))
		}
		w.WriteHeader(http.StatusPermanentRedirect)
		return
	}

	// Create the file of a complete session, which only now becomes visible.
	f := s.storeUpload(ss.meta, ss.data, ss.corrupt)
	s.mtx.Lock()
	ss.done = s.files[f.ID]
	s.mtx.Unlock()
	writeFile(w, http.StatusCreated, f)
}

// takeChunkLocked appends a chunk that continues the session at a whole
// unit. It returns the session's file once complete, or an error status.
func (s *Server) takeChunkLocked(ss *session, call Call, body []byte) (int, *File, error) {
	// Refuse a gone session and answer a completed one with its file.
	if ss == nil {
		return http.StatusNotFound, nil, errors.New("upload session not found")
	}
	if ss.done != nil {
		f := *ss.done
		return 0, &f, nil
	}
	if call.Kind != KindChunk {
		return 0, nil, nil
	}

	// Check the chunk continues the session on the unit grid.
	start, end, total, ok := parseContentRange(call.ContentRange)
	switch {
	case !ok || total != ss.total || end-start+1 != int64(len(body)):
		return http.StatusBadRequest, nil, errors.Errorf("content range %s does not match the body", call.ContentRange)
	case start != int64(len(ss.data)):
		return http.StatusBadRequest, nil, errors.Errorf("chunk starts at %d, want %d", start, len(ss.data))
	case end+1 != total && len(body)%ChunkUnit != 0:
		return http.StatusBadRequest, nil, errors.New("chunk length is not a multiple of 256 KiB")
	}

	// Append it.
	ss.data = append(ss.data, body...)
	return 0, nil, nil
}

// serveDelete removes a file.
func (s *Server) serveDelete(w http.ResponseWriter, r *http.Request) {
	// Remove the file and answer with no content.
	id := strings.TrimPrefix(r.URL.Path, "/drive/v3/files/")
	s.mtx.Lock()
	delete(s.files, id)
	s.mtx.Unlock()
	w.WriteHeader(http.StatusNoContent)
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
