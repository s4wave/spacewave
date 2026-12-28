//go:build !js

package entrypoint_browser_bundle

// BrowserIceServer is a trusted ICE server embedded in the document shell.
type BrowserIceServer struct {
	// URLs lists the server's STUN or TURN URLs.
	URLs []string `json:"urls"`
	// Username is the TURN username, if any.
	Username string `json:"username,omitempty"`
	// Credential is the TURN credential, if any.
	Credential string `json:"credential,omitempty"`
}
