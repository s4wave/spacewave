package bldr_plugin

import (
	"time"

	"github.com/aperturerobotics/starpc/srpc"
	yamux "github.com/libp2p/go-yamux/v5"
)

// pipeWriteTimeout bounds one write on a plugin pipe. The pipe closes when
// either process ends, so a shorter timeout would only cut the link of a live
// process that a busy machine keeps from reading.
const pipeWriteTimeout = 24 * time.Hour

// NewPipeYamuxConfig returns the yamux settings for both ends of the pipe
// between the plugin host and a plugin process on the same machine.
func NewPipeYamuxConfig() *yamux.Config {
	conf := srpc.NewYamuxConfig()
	conf.EnableKeepAlive = false
	conf.ConnectionWriteTimeout = pipeWriteTimeout
	return conf
}
