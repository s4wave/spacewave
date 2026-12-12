package saucer

import (
	"context"
	"encoding/binary"
	"io"
	"maps"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"

	"github.com/aperturerobotics/fastjson"
	"github.com/aperturerobotics/starpc/srpc"
	frontend "github.com/s4wave/spacewave/bldr/frontend"
	bldr_plugin "github.com/s4wave/spacewave/bldr/plugin"
	web_entrypoint_index "github.com/s4wave/spacewave/bldr/web/entrypoint/index"
	web_fetch "github.com/s4wave/spacewave/bldr/web/fetch"
	"github.com/sirupsen/logrus"
)

// MaxFrameSize is the maximum size of a length-prefixed frame.
var MaxFrameSize uint32 = 10 * 1024 * 1024 // 10MB

// RequestHandler accepts yamux streams from C++ and routes FetchRequest/FetchResponse.
type RequestHandler struct {
	le      *logrus.Entry
	docMgr  *DocumentManager
	handler http.HandlerFunc

	bootstrapHTML string
	entrypointJS  string
}

// NewRequestHandler constructs a new RequestHandler.
func NewRequestHandler(
	le *logrus.Entry,
	docMgr *DocumentManager,
	handler http.HandlerFunc,
	bootstrapHTML string,
	entrypointJS string,
) *RequestHandler {
	return &RequestHandler{
		le:            le,
		docMgr:        docMgr,
		handler:       handler,
		bootstrapHTML: bootstrapHTML,
		entrypointJS:  entrypointJS,
	}
}

// AcceptStreams accepts yamux streams from the muxed connection and handles each.
func (h *RequestHandler) AcceptStreams(ctx context.Context, mc srpc.MuxedConn) error {
	for {
		stream, err := mc.AcceptStream()
		if err != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return ctxErr
			}
			return err
		}
		go h.handleStream(ctx, stream)
	}
}

// handleStream handles a single yamux stream carrying FetchRequest/FetchResponse.
func (h *RequestHandler) handleStream(ctx context.Context, rwc io.ReadWriteCloser) {
	// Close the stream when the request completes.
	defer rwc.Close()

	// Derive the request context from the stream context.
	subCtx, subCtxCancel := context.WithCancel(ctx)
	defer subCtxCancel()

	// Read the first frame: FetchRequestInfo.
	reqMsg, err := readFrame(rwc)
	if err != nil {
		h.le.WithError(err).Debug("failed to read request frame")
		return
	}

	// Unmarshal the fetch request.
	req := &web_fetch.FetchRequest{}
	if err := req.UnmarshalVT(reqMsg); err != nil {
		h.le.WithError(err).Debug("failed to unmarshal fetch request")
		return
	}

	// Validate the request info is present.
	info := req.GetRequestInfo()
	if info == nil {
		h.le.Debug("first fetch request frame missing request_info")
		return
	}

	// Build a streaming body reader if the request has a body.
	var body io.Reader
	if info.GetHasBody() {
		body = &fetchBodyReader{rwc: rwc}
	}

	// Build the http request from the fetch info.
	httpReq, err := info.ToHttpRequest(subCtx, body)
	if err != nil {
		h.le.WithError(err).Debug("failed to build http request from fetch info")
		return
	}

	// Build a response writer that sends FetchResponse frames.
	rw := newFramedResponseWriter(rwc)

	// Add CORS headers.
	rw.allowCrossOrigin()

	// Route the request by path and method.
	path := httpReq.URL.Path

	// Serve the bootstrap, entrypoint, OPTIONS, or handler route.
	switch {
	case path == "/" || path == "" || path == "/index.html":
		h.serveBootstrapHTML(rw, httpReq)
	case path == "/entrypoint.mjs":
		h.serveEntrypointJS(rw, httpReq)
	case httpReq.Method == "OPTIONS":
		rw.WriteHeader(204)
	default:
		// Delegate to the http handler (includes /b/saucer/* and ServiceWorkerHost routes).
		h.handler.ServeHTTP(rw, httpReq)
	}

	// Send the final done frame.
	rw.finish()
}

// serveBootstrapHTML serves the bootstrap HTML at / or /index.html, injecting
// the live frontend import map and boot script when a devtool Frontend service
// is reachable on the host bus.
func (h *RequestHandler) serveBootstrapHTML(rw http.ResponseWriter, req *http.Request) {
	// Return 404 when no bootstrap HTML is configured.
	if h.bootstrapHTML == "" {
		rw.WriteHeader(404)
		_, _ = rw.Write([]byte("Bootstrap HTML not configured"))
		return
	}

	// Probe the host's live Frontend service for dev import map bindings.
	html := h.patchBootstrapForLiveFrontend(req.Context(), h.bootstrapHTML)
	rw.Header().Set("Content-Type", "text/html")
	rw.WriteHeader(200)
	_, _ = rw.Write([]byte(html))
}

// patchBootstrapForLiveFrontend merges live frontend webPkgImports and swaps
// the entrypoint script to the frontend boot module when a dev Frontend
// service answers on plugin-host/. Snapshot builds get html unchanged.
func (h *RequestHandler) patchBootstrapForLiveFrontend(ctx context.Context, html string) string {
	// Ask the runtime HTTP handler for the live frontend bootstrap metadata.
	prefix := frontend.ServiceRoutePrefix(bldr_plugin.HostServiceIDPrefix + frontend.SRPCFrontendServiceID)
	probeReq := httptest.NewRequest(http.MethodGet, prefix+"__bldr-bootstrap/imports.json", nil).WithContext(ctx)
	probeRec := httptest.NewRecorder()
	h.handler(probeRec, probeReq)
	if probeRec.Code != http.StatusOK {
		return html
	}

	// Decode the live import map entries with fastjson.
	liveImports := parseImportMapJSON(probeRec.Body.Bytes())

	// Merge live imports into the existing <script type="importmap"> block.
	if len(liveImports) > 0 {
		const openTag = `<script type="importmap">`
		const closeTag = `</script>`
		if start := strings.Index(html, openTag); start >= 0 {
			bodyStart := start + len(openTag)
			if end := strings.Index(html[bodyStart:], closeTag); end >= 0 {
				existing := parseImportMapJSON([]byte(html[bodyStart : bodyStart+end]))
				if existing == nil {
					existing = make(map[string]string, len(liveImports))
				}
				maps.Copy(existing, liveImports)
				merged := web_entrypoint_index.ImportMap{Imports: existing}.String()
				html = html[:bodyStart] + merged + html[bodyStart+end:]
			}
		}
	}

	// Point the module script at the live frontend boot module.
	bootSrc := prefix + "__bldr-bootstrap/boot.mjs?entry=/entrypoint.mjs"
	return strings.Replace(html, `src="/entrypoint.mjs"`, `src="`+bootSrc+`"`, 1)
}

// parseImportMapJSON extracts the string entries of an importmap JSON object.
func parseImportMapJSON(raw []byte) map[string]string {
	// Parse the root JSON object and read its imports sub-object.
	val, err := fastjson.ParseBytes(raw)
	if err != nil {
		return nil
	}
	obj := val.GetObject("imports")
	if obj == nil {
		return nil
	}

	// Copy each string mapping into a Go map.
	out := make(map[string]string, obj.Len())
	obj.Visit(func(key []byte, v *fastjson.Value) {
		if sb, err := v.StringBytes(); err == nil {
			out[string(key)] = string(sb)
		}
	})
	return out
}

// serveEntrypointJS serves the entrypoint JS module at /entrypoint.mjs.
func (h *RequestHandler) serveEntrypointJS(rw http.ResponseWriter, req *http.Request) {
	if h.entrypointJS == "" {
		rw.WriteHeader(404)
		_, _ = rw.Write([]byte("Entrypoint not configured"))
		return
	}
	rw.Header().Set("Content-Type", "text/javascript")
	rw.WriteHeader(200)
	_, _ = rw.Write([]byte(h.entrypointJS))
}

// fetchBodyReader reads FetchRequestData frames from the stream as an io.Reader.
type fetchBodyReader struct {
	rwc    io.Reader
	buf    []byte
	done   bool
	bufOff int
}

// Read implements io.Reader.
func (r *fetchBodyReader) Read(p []byte) (int, error) {
	// Drain the buffer first.
	if r.bufOff < len(r.buf) {
		n := copy(p, r.buf[r.bufOff:])
		r.bufOff += n
		return n, nil
	}

	// Report EOF when the body is already complete.
	if r.done {
		return 0, io.EOF
	}

	// Read the next frame.
	frame, err := readFrame(r.rwc)
	if err != nil {
		return 0, err
	}

	// Unmarshal the request data frame.
	msg := &web_fetch.FetchRequest{}
	if err := msg.UnmarshalVT(frame); err != nil {
		return 0, err
	}

	// Report EOF when the frame carries no request data.
	data := msg.GetRequestData()
	if data == nil {
		return 0, io.EOF
	}

	// Record the done flag and buffer the frame data.
	if data.GetDone() {
		r.done = true
	}

	// Buffer the frame data for reads.
	r.buf = data.GetData()
	r.bufOff = 0

	// Copy the buffered data into the caller's buffer.
	n := copy(p, r.buf)
	r.bufOff = n
	if n == 0 && r.done {
		return 0, io.EOF
	}
	return n, nil
}

// framedResponseWriter sends FetchResponse frames over a stream.
type framedResponseWriter struct {
	w      io.Writer
	header http.Header
	sent   bool
	err    error
}

// newFramedResponseWriter constructs a framedResponseWriter.
func newFramedResponseWriter(w io.Writer) *framedResponseWriter {
	return &framedResponseWriter{
		w:      w,
		header: http.Header{},
	}
}

// allowCrossOrigin permits the web client to use the streamed response.
func (rw *framedResponseWriter) allowCrossOrigin() {
	rw.header.Set("Access-Control-Allow-Origin", "*")
	rw.header.Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
	rw.header.Set("Access-Control-Allow-Headers", "*")
}

// Header returns the header map for the response.
func (rw *framedResponseWriter) Header() http.Header {
	return rw.header
}

// WriteHeader sends the response headers as a FetchResponse_ResponseInfo frame.
func (rw *framedResponseWriter) WriteHeader(statusCode int) {
	// Skip duplicate header writes.
	if rw.sent {
		return
	}
	rw.sent = true

	// Marshal and send the response info frame.
	resp := web_fetch.BuildFetchResponse_Info(rw.header, statusCode)
	data, err := resp.MarshalVT()
	if err != nil {
		rw.err = err
		return
	}
	if err := writeFrame(rw.w, data); err != nil {
		rw.err = err
	}
}

// Write writes response body data as FetchResponse_ResponseData frames.
func (rw *framedResponseWriter) Write(p []byte) (int, error) {
	// Send the implicit 200 header before the first body write.
	if !rw.sent {
		rw.WriteHeader(200)
	}
	if rw.err != nil {
		return 0, rw.err
	}

	// Marshal and send the response data frame.
	resp := web_fetch.BuildFetchResponse_Data(p, false)
	data, err := resp.MarshalVT()
	if err != nil {
		return 0, err
	}
	if err := writeFrame(rw.w, data); err != nil {
		return 0, err
	}
	return len(p), nil
}

// finish sends the final done frame.
func (rw *framedResponseWriter) finish() {
	// Send the implicit 200 header before the final frame.
	if !rw.sent {
		rw.WriteHeader(200)
	}

	// Marshal and send the final done frame.
	resp := web_fetch.BuildFetchResponse_Data(nil, true)
	data, err := resp.MarshalVT()
	if err != nil {
		return
	}
	_ = writeFrame(rw.w, data)
}

// readFrame reads a LittleEndian uint32 length-prefixed frame.
func readFrame(r io.Reader) ([]byte, error) {
	// Read the length prefix and validate the frame size.
	lenBuf := make([]byte, 4)
	if _, err := io.ReadFull(r, lenBuf); err != nil {
		return nil, err
	}
	msgLen := binary.LittleEndian.Uint32(lenBuf)
	if msgLen > MaxFrameSize {
		return nil, io.ErrShortBuffer
	}

	// Read the frame payload.
	data := make([]byte, msgLen)
	if _, err := io.ReadFull(r, data); err != nil {
		return nil, err
	}
	return data, nil
}

// writeFrame writes a LittleEndian uint32 length-prefixed frame.
func writeFrame(w io.Writer, data []byte) error {
	// Reject frames larger than the wire format allows.
	if uint64(len(data)) > math.MaxUint32 {
		return io.ErrShortBuffer
	}

	// Write the length prefix, then the payload.
	lenBuf := make([]byte, 4)
	binary.LittleEndian.PutUint32(lenBuf, uint32(len(data))) //nolint:gosec
	if _, err := w.Write(lenBuf); err != nil {
		return err
	}
	_, err := w.Write(data)
	return err
}

// _ is a type assertion
var _ http.ResponseWriter = (*framedResponseWriter)(nil)
