//go:build !js

package spacewave_cli

import (
	"github.com/aperturerobotics/protobuf-go-lite/types/known/wrapperspb"
	"github.com/aperturerobotics/starpc/srpc"
	block_store_s3 "github.com/s4wave/spacewave/db/block/store/s3"
)

const (
	// packReclaimControlServiceID is registered only on the daemon's protected Unix socket.
	packReclaimControlServiceID = "spacewave.cli.pack_reclaim"
	// packReclaimSetModeMethodID sets the reclaim mode of the daemon process
	// and returns the mode it replaced.
	packReclaimSetModeMethodID = "SetMode"
)

// packReclaimControlHandler sets the daemon's pack reclaim mode at runtime.
type packReclaimControlHandler struct{}

// GetServiceID returns the pack reclaim control service identifier.
func (packReclaimControlHandler) GetServiceID() string {
	return packReclaimControlServiceID
}

// GetMethodIDs returns the pack reclaim methods.
func (packReclaimControlHandler) GetMethodIDs() []string {
	return []string{packReclaimSetModeMethodID}
}

// InvokeMethod sets the mode named in the request, or only reports the
// current one for an empty name.
func (packReclaimControlHandler) InvokeMethod(serviceID, methodID string, strm srpc.Stream) (bool, error) {
	// Read the request for this method only.
	if serviceID != packReclaimControlServiceID || methodID != packReclaimSetModeMethodID {
		return false, nil
	}
	var req wrapperspb.StringValue
	if err := strm.MsgRecv(&req); err != nil {
		return true, err
	}

	// Set the named mode, and answer with the one it replaced.
	prev := block_store_s3.GetReclaimMode()
	if name := req.GetValue(); name != "" {
		mode, err := block_store_s3.ParseReclaimMode(name)
		if err != nil {
			return true, err
		}
		prev = block_store_s3.SwapReclaimMode(mode)
	}
	if err := strm.MsgSend(wrapperspb.String(prev.String())); err != nil {
		return true, err
	}
	return true, strm.CloseSend()
}

// _ checks the daemon mux's handler contract.
var _ srpc.Handler = packReclaimControlHandler{}
