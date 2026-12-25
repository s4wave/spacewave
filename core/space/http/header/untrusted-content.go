package space_http_header

import "net/http"

// SetUntrustedContentHeaders sets the headers for a file that a Space's
// writers author. A browser that opens the file as a page gives it an origin
// of its own, runs none of its scripts, follows none of its automatic redirects
// and never treats it as another type. The page loads nothing from another
// server. A link followed from it leaves out the page's address, unless the file
// sets a referrer policy of its own. The app's own pages can still show the file
// as an image or media, or fetch it.
func SetUntrustedContentHeaders(w http.ResponseWriter) {
	w.Header().Set("Content-Security-Policy", "sandbox; default-src 'none'")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("X-Content-Type-Options", "nosniff")
}
