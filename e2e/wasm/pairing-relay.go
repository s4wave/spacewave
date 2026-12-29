//go:build !js

package wasm

import (
	"io"
	"net/http"
	"sync"

	api "github.com/s4wave/spacewave/core/provider/spacewave/api"
)

// registerE2EPairingRelay serves pairing codes on the loopback fixture. Each
// code resolves once, as at the real relay. It checks no signature.
func registerE2EPairingRelay(mux *http.ServeMux) {
	// Register a code for the peer that offers its account.
	var mtx sync.Mutex
	codes := make(map[string]string)
	mux.HandleFunc("POST /api/pair", func(w http.ResponseWriter, r *http.Request) {
		// Decode the pairing code registration request.
		body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		req := &api.PairingRequest{}
		if err != nil || req.UnmarshalVT(body) != nil || req.GetCode() == "" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}

		// Store the peer ID under its code.
		mtx.Lock()
		codes[req.GetCode()] = req.GetPeerId()
		mtx.Unlock()
		w.WriteHeader(http.StatusCreated)
	})

	// Resolve and forget a code.
	mux.HandleFunc("GET /api/pair/{code}", func(w http.ResponseWriter, r *http.Request) {
		// Consume the code once.
		code := r.PathValue("code")
		mtx.Lock()
		peerID, ok := codes[code]
		delete(codes, code)
		mtx.Unlock()
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}

		// Encode and return the offering peer ID.
		data, err := (&api.PairingResponse{PeerId: peerID}).MarshalVT()
		if err != nil {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		_, _ = w.Write(data)
	})
}
