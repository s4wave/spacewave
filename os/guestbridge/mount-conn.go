package guestbridge

import (
	"errors"
	"io"
	"path"
	"sync"
)

// maxMountData bounds the bytes one DATA frame carries.
const maxMountData = 32 << 10

// ErrMountTarget is returned for a guest mount target that is not a clean
// absolute path below the root.
var ErrMountTarget = errors.New("guestbridge: mount target must be a clean absolute path below /")

// CheckMountTarget refuses a target the guest cannot mount at.
func CheckMountTarget(target string) error {
	if !path.IsAbs(target) || path.Clean(target) != target || target == "/" {
		return ErrMountTarget
	}
	return nil
}

// MountStream is either end of a Mount RPC.
type MountStream interface {
	// Send transmits one frame.
	Send(*MountFrame) error
	// Recv waits for the next frame.
	Recv() (*MountFrame, error)
	// Close ends the RPC in both directions.
	Close() error
}

// MountConn carries a byte connection in the DATA frames of a Mount stream. One
// goroutine may read while others write.
type MountConn struct {
	// strm is the Mount RPC.
	strm MountStream
	// onControl receives each frame that is not DATA, on the reading goroutine.
	onControl func(*MountFrame)
	// unread is the rest of the last DATA frame.
	unread []byte
	// sendMtx serializes sends, so a control frame never splits a DATA frame.
	sendMtx sync.Mutex
}

// NewMountConn wraps strm. onControl must not block.
func NewMountConn(strm MountStream, onControl func(*MountFrame)) *MountConn {
	return &MountConn{strm: strm, onControl: onControl}
}

// Read returns bytes of the next DATA frame, passing any control frame before it
// to onControl.
func (c *MountConn) Read(p []byte) (int, error) {
	// Receive until a frame carries data.
	for len(c.unread) == 0 {
		frame, err := c.strm.Recv()
		if err != nil {
			return 0, err
		}
		if frame.GetKind() == MountFrameKind_MOUNT_FRAME_KIND_DATA {
			c.unread = frame.GetData()
			continue
		}
		c.onControl(frame)
	}

	// Hand out what fits and keep the rest for the next read.
	n := copy(p, c.unread)
	c.unread = c.unread[n:]
	return n, nil
}

// Write sends p in bounded DATA frames.
func (c *MountConn) Write(p []byte) (int, error) {
	var sent int
	for sent < len(p) {
		end := min(sent+maxMountData, len(p))
		if err := c.SendControl(&MountFrame{Kind: MountFrameKind_MOUNT_FRAME_KIND_DATA, Data: p[sent:end]}); err != nil {
			return sent, err
		}
		sent = end
	}
	return sent, nil
}

// SendControl sends one frame between the DATA frames.
func (c *MountConn) SendControl(frame *MountFrame) error {
	c.sendMtx.Lock()
	defer c.sendMtx.Unlock()
	return c.strm.Send(frame)
}

// Close ends the Mount RPC.
func (c *MountConn) Close() error {
	return c.strm.Close()
}

// _ is a type assertion
var _ io.ReadWriteCloser = (*MountConn)(nil)
