package space_http_header

import "net/http"

// SetUntrustedContentHeaders sets the headers for a file that a Space's
// writers author. A browser that opens the file as a page gives it an origin
// of its own and runs none of its scripts, and never treats it as another
// type. Images, media and fetches from the app's own pages are unaffected.
func SetUntrustedContentHeaders(w http.ResponseWriter) {
	w.Header().Set("Content-Security-Policy", "sandbox")
	w.Header().Set("X-Content-Type-Options", "nosniff")
}
