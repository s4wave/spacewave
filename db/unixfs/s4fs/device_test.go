package unixfs_s4fs

import (
	"encoding/binary"
	"io/fs"
	"testing"
)

// TestWireRequestResponseRoundTrip verifies binary layout compatibility with
// os/skiff/spacewave/os/s4fs-kmod/s4fs_proto.h.
func TestWireRequestResponseRoundTrip(t *testing.T) {
	// Encode a wire write request matching struct s4fs_req.
	reqBuf := make([]byte, WireReqSize)
	binary.LittleEndian.PutUint64(reqBuf[0:8], 42)
	binary.LittleEndian.PutUint64(reqBuf[8:16], 3)
	binary.LittleEndian.PutUint64(reqBuf[16:24], 7)
	binary.LittleEndian.PutUint64(reqBuf[24:32], 4096)
	binary.LittleEndian.PutUint32(reqBuf[32:36], uint32(OpWritePage))
	binary.LittleEndian.PutUint32(reqBuf[36:40], 5)
	binary.LittleEndian.PutUint32(reqBuf[40:44], 4)
	binary.LittleEndian.PutUint32(reqBuf[44:48], 0o640)
	copy(reqBuf[48:], "test")
	copy(reqBuf[304:], "hello")

	req, err := DecodeWireRequest(reqBuf)
	if err != nil {
		t.Fatalf("DecodeWireRequest: %v", err)
	}
	if req.ID != 42 || req.Gen != 3 || req.Inode != 7 || req.Offset != 4096 ||
		req.Op != OpWritePage || req.Name != "test" || string(req.Data) != "hello" {
		t.Fatalf("unexpected decoded request: %+v", req)
	}

	// Encode a wire response and verify mode, flags, and payload fields.
	respBuf := make([]byte, WireRespSize)
	err = EncodeWireResponse(respBuf, Response{
		ID:        42,
		Gen:       3,
		Err:       ErrOK,
		Cacheable: true,
		Inode:     9,
		Mode:      fs.ModeDir | 0o755,
		Size:      128,
		Data:      []byte("world"),
	})
	if err != nil {
		t.Fatalf("EncodeWireResponse: %v", err)
	}
	if got := binary.LittleEndian.Uint32(respBuf[20:24]); got != WireFlagCacheable {
		t.Fatalf("expected cacheable flag, got %d", got)
	}
	if got := binary.LittleEndian.Uint32(respBuf[32:36]); got != 0o040755 {
		t.Fatalf("expected Linux S_IFDIR|0755 (040755), got %o", got)
	}
	if got := string(respBuf[48:53]); got != "world" {
		t.Fatalf("expected payload world, got %q", got)
	}
}
