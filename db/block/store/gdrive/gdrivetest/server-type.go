package gdrivetest

import (
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/aperturerobotics/fastjson"
	"github.com/pkg/errors"
)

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

	// Count those of the kinds, each looked up in a set of them.
	want := make(map[string]struct{}, len(kinds))
	for _, kind := range kinds {
		want[kind] = struct{}{}
	}
	n := 0
	for _, c := range calls {
		if _, ok := want[c.Kind]; ok {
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
	// Index the parents once, then walk the children by name.
	wanted := make(map[string]struct{}, len(parents))
	for _, id := range parents {
		wanted[id] = struct{}{}
	}
	var ids []string
	for _, f := range s.sortedLocked() {
		inParent := false
		for _, id := range f.Parents {
			if _, ok := wanted[id]; ok {
				inParent = true
				break
			}
		}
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
