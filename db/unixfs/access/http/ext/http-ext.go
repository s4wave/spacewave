package unixfs_access_http_ext

import (
	"errors"
	"io"
	"io/fs"
	"net/http"
	"path"
	"strconv"
	"strings"

	"github.com/aperturerobotics/go-brotli-decoder"
)

// NewFileServerExt builds a new http.FileServer which has extended content-type support.
func NewFileServerExt(hfs http.FileSystem) http.Handler {
	handler := http.FileServer(hfs)
	handlerFunc := func(rw http.ResponseWriter, req *http.Request) {
		// Match file suffixes against the current request path.
		hasSuffix := func(suffix string) bool {
			return strings.HasSuffix(req.URL.Path, suffix)
		}

		// Set the browser MIME type for WebAssembly files.
		if hasSuffix(".wasm") || hasSuffix(".wasm.br") {
			rw.Header().Set("Content-Type", "application/wasm")
		}

		// fetch() does not set Accept-Encoding nor does it handle Content-Encoding.
		// https://stackoverflow.com/questions/78295701/fetch-set-accept-encoding-and-honor-content-encoding
		// If the content is brotli encoded (ends with .br) and
		// Accept-Encoding excludes br, decompress the content here.
		if hasSuffix(".br") {
			acceptsBr := acceptsEncoding(req.Header.Get("accept-encoding"), "br")
			if !acceptsBr {
				f, err := hfs.Open(path.Clean(req.URL.Path))
				if err != nil {
					msg, code := ToHTTPError(err)
					http.Error(rw, msg, code)
					return
				}

				defer f.Close()

				// Omit the Content-Length header because
				// the handler does not know the decompressed
				// length.
				brReader := brotli.NewReader(f)
				_, err = io.Copy(rw, brReader)
				if err != nil {
					http.Error(rw, err.Error(), 500)
				}

				// done
				return
			} else {
				rw.Header().Set("Content-Encoding", "br")
			}
		}

		// Expose encoded response metadata and restore the source file length.
		if rw.Header().Get("Content-Encoding") != "" {
			rw.Header().Add("Access-Control-Expose-Headers", "Content-Encoding")
			rw.Header().Add("Vary", "Content-Encoding")

			// XXX: When setting Content-Encoding, Go will drop the Content-Length header.
			// https://github.com/golang/go/issues/66735
			// https://github.com/golang/go/blob/9f136650/src/net/http/fs.go#L377
			var st fs.FileInfo
			cleanPath := path.Clean("/" + req.URL.Path)
			f, err := hfs.Open(cleanPath)
			if err == nil {
				st, err = f.Stat()
				_ = f.Close()
			}
			if err != nil {
				msg, code := ToHTTPError(err)
				http.Error(rw, msg, code)
				return
			}
			rw.Header().Add("Content-Length", strconv.Itoa(int(st.Size())))
		}

		// Serve requests that need no custom decompression through FileServer.
		handler.ServeHTTP(rw, req)
	}

	return http.HandlerFunc(handlerFunc)
}

// ToHTTPError maps filesystem errors to HTTP messages and status codes.
// (https://github.com/golang/go/blob/9f1366508/src/net/http/fs.go#L723).
func ToHTTPError(err error) (msg string, httpStatus int) {
	if errors.Is(err, fs.ErrNotExist) {
		return "404 page not found", http.StatusNotFound
	}
	if errors.Is(err, fs.ErrPermission) {
		return "403 Forbidden", http.StatusForbidden
	}
	// Default:
	return "500 Internal Server Error", http.StatusInternalServerError
}

// acceptsEncoding reports whether an HTTP Accept-Encoding header lists encoding.
func acceptsEncoding(header, encoding string) bool {
	for header != "" {
		token, rest, found := strings.Cut(header, ",")
		if strings.EqualFold(strings.TrimSpace(token), encoding) {
			return true
		}
		if !found {
			break
		}
		header = rest
	}
	return false
}
