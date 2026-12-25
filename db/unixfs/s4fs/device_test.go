package unixfs_s4fs

import (
	"encoding/binary"
	"io/fs"
	"testing"
	"time"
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
	binary.LittleEndian.PutUint64(reqBuf[48:56], 1700000000123456789)
	copy(reqBuf[56:], "test")
	copy(reqBuf[312:], "hello")

	req, err := DecodeWireRequest(reqBuf)
	if err != nil {
		t.Fatalf("DecodeWireRequest: %v", err)
	}
	if req.ID != 42 || req.Gen != 3 || req.Inode != 7 || req.Offset != 4096 ||
		req.Op != OpWritePage || req.Name != "test" || string(req.Data) != "hello" ||
		!req.Mtime.Equal(time.Unix(1700000000, 123456789)) {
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
		Mtime:     time.Unix(3, 4),
		Version:   5, ParentVersion: 6, Lost: 7,
		Data: []byte("world"),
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
	for at, want := range map[int]uint64{48: 5, 56: 6, 64: 3_000_000_004, 72: 7} {
		if got := binary.LittleEndian.Uint64(respBuf[at:]); got != want {
			t.Fatalf("field at %d is %d, want %d", at, got, want)
		}
	}
	if got := string(respBuf[80:85]); got != "world" {
		t.Fatalf("expected payload world, got %q", got)
	}

	// A frame with an invalid field still names its caller.
	binary.LittleEndian.PutUint64(reqBuf[24:32], 1<<63)
	if req, err := DecodeWireRequest(reqBuf); err == nil || req.ID != 42 || req.Op != 0 {
		t.Fatalf("invalid frame decoded to %+v, %v", req, err)
	}
}

// TestWireResponseKeepsErrors verifies that no error leaves as the 0 of a success,
// and that the kernel gets only codes it knows.
func TestWireResponseKeepsErrors(t *testing.T) {
	buf := make([]byte, WireRespSize)
	for code, want := range map[ErrCode]ErrCode{
		ErrOK: ErrOK, ErrSTALE: ErrSTALE, maxErrno: maxErrno,
		maxErrno + 1: ErrIO, -1: ErrIO, -ErrNOENT: ErrIO, -1 << 31: ErrIO,
	} {
		if err := EncodeWireResponse(buf, Response{Err: code}); err != nil {
			t.Fatal(err)
		}
		if got := ErrCode(binary.LittleEndian.Uint32(buf[16:20])); got != want { //nolint:gosec // reads back what was written
			t.Errorf("code %d left as %d, want %d", code, got, want)
		}
	}
}

// readWireDirents returns the names in a readdir reply and whether the
// directory has more.
func readWireDirents(frame []byte) ([]string, bool) {
	// Walk the (type, length, name) records.
	var names []string
	data := frame[wireRespHeader:][:binary.LittleEndian.Uint32(frame[36:40])]
	for len(data) > 0 {
		end := direntHeader + int(data[1])
		names = append(names, string(data[direntHeader:end]))
		data = data[end:]
	}
	return names, binary.LittleEndian.Uint32(frame[20:24])&WireFlagMore != 0
}
