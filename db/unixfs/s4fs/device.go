package unixfs_s4fs

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"io/fs"
	"math"
	"os"
	"sync"
)

const (
	// WireMaxName matches S4FS_MAX_NAME in s4fs_proto.h.
	WireMaxName = 256
	// WireMaxPageData matches S4FS_MAX_PAGE_DATA in s4fs_proto.h (128 KiB).
	WireMaxPageData = 131072
	// WireReqSize is the exact byte size of struct s4fs_req.
	WireReqSize = 48 + WireMaxName + WireMaxPageData
	// WireRespSize is the exact byte size of struct s4fs_resp.
	WireRespSize = 48 + WireMaxPageData
	// WireFlagCacheable matches S4FS_FLAG_CACHEABLE in s4fs_proto.h.
	WireFlagCacheable uint32 = 0x1
)

// DecodeWireRequest decodes a struct s4fs_req frame from buf.
func DecodeWireRequest(buf []byte) (Request, error) {
	// Validate buffer length before decoding fixed fields.
	if len(buf) < WireReqSize {
		return Request{}, errors.New("s4fs: short wire request")
	}
	nameLen := min(int(binary.LittleEndian.Uint32(buf[40:44])), WireMaxName)
	dataLen := min(int(binary.LittleEndian.Uint32(buf[36:40])), WireMaxPageData)
	rawOp := binary.LittleEndian.Uint32(buf[32:36])
	if rawOp > math.MaxUint8 {
		return Request{}, errors.New("s4fs: invalid wire op")
	}
	op := Op(rawOp)
	rawOff := binary.LittleEndian.Uint64(buf[24:32])
	if rawOff > math.MaxInt64 {
		return Request{}, errors.New("s4fs: offset overflow")
	}

	// Copy payload bytes for write and rename requests to avoid extra allocations.
	var data []byte
	if (op == OpWritePage || op == OpRename) && dataLen > 0 {
		data = make([]byte, dataLen)
		copy(data, buf[304:304+dataLen])
	}
	return Request{
		ID:     binary.LittleEndian.Uint64(buf[0:8]),
		Gen:    binary.LittleEndian.Uint64(buf[8:16]),
		Inode:  binary.LittleEndian.Uint64(buf[16:24]),
		Offset: int64(rawOff),
		Op:     op,
		Size:   binary.LittleEndian.Uint32(buf[36:40]),
		Mode:   fs.FileMode(binary.LittleEndian.Uint32(buf[44:48])) & fs.ModePerm,
		Name:   string(buf[48 : 48+nameLen]),
		Data:   data,
	}, nil
}

// EncodeWireResponse encodes resp into a struct s4fs_resp frame in dst.
func EncodeWireResponse(dst []byte, resp Response) error {
	// Validate output buffer size and zero the fixed header.
	if len(dst) < WireRespSize {
		return errors.New("s4fs: short wire response buffer")
	}
	clear(dst[:48])

	// Write the response metadata header fields in little-endian layout.
	binary.LittleEndian.PutUint64(dst[0:8], resp.ID)
	binary.LittleEndian.PutUint64(dst[8:16], resp.Gen)
	errVal := max(int32(resp.Err), 0)
	binary.LittleEndian.PutUint32(dst[16:20], uint32(errVal))
	if resp.Cacheable {
		binary.LittleEndian.PutUint32(dst[20:24], WireFlagCacheable)
	}
	binary.LittleEndian.PutUint64(dst[24:32], resp.Inode)
	binary.LittleEndian.PutUint32(dst[32:36], encodeLinuxMode(resp.Mode))
	binary.LittleEndian.PutUint64(dst[40:48], resp.Size)

	// Pack either directory entries or page data into the trailing payload.
	if len(resp.Entries) > 0 {
		n := packWireDirents(dst[48:48+WireMaxPageData], resp.Entries)
		binary.LittleEndian.PutUint32(dst[36:40], uint32(max(n, 0))) //nolint:gosec // n <= WireMaxPageData
		return nil
	}
	n := min(len(resp.Data), WireMaxPageData)
	copy(dst[48:48+n], resp.Data[:n])
	binary.LittleEndian.PutUint32(dst[36:40], uint32(n)) //nolint:gosec // n <= WireMaxPageData
	return nil
}

// ServeDevice opens devPath (for example "/dev/s4fs") and serves concurrent
// kernel requests until ctx is canceled.
func ServeDevice(ctx context.Context, devPath string, srv *Server) error {
	// Open the character device and delegate to ServeOpenDevice.
	dev, err := os.OpenFile(devPath, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	return ServeOpenDevice(ctx, dev, srv)
}

// ServeOpenDevice serves concurrent kernel requests on an already-open /dev/s4fs
// file until ctx is canceled. On Linux it negotiates the mmap shared-memory ring
// buffer first, falling back to character read/write when unavailable. Closing
// dev on cancel wakes every pending kernel caller with EIO per S4FSProtocol.tla.
func ServeOpenDevice(ctx context.Context, dev *os.File, srv *Server) error {
	// Prefer the zero-copy mmap shared-memory ring buffer when supported.
	if handled, err := tryServeRing(ctx, dev, srv); handled {
		return err
	}

	// Close dev when ctx cancels so blocked kernel readers wake with EIO.
	stopClose := context.AfterFunc(ctx, func() {
		_ = dev.Close()
	})
	defer func() {
		stopClose()
		_ = dev.Close()
	}()

	// Run concurrent workers reading requests and writing replies on dev.
	var wg sync.WaitGroup
	for range srv.workers {
		wg.Go(func() {
			reqBuf := make([]byte, WireReqSize)
			respBuf := make([]byte, WireRespSize)
			for ctx.Err() == nil {
				n, rerr := dev.Read(reqBuf)
				if rerr != nil {
					if errors.Is(rerr, io.EOF) || ctx.Err() != nil {
						return
					}
					return
				}
				if n < WireReqSize {
					continue
				}
				req, derr := DecodeWireRequest(reqBuf)
				if derr != nil {
					continue
				}
				srv.SyncGeneration(req.Gen)
				resp := srv.Handle(ctx, req)
				if eerr := EncodeWireResponse(respBuf, resp); eerr != nil {
					continue
				}
				if _, werr := dev.Write(respBuf); werr != nil {
					return
				}
			}
		})
	}
	wg.Wait()
	return nil
}

// encodeLinuxMode converts a Go fs.FileMode into a Linux umode_t.
func encodeLinuxMode(fm fs.FileMode) uint32 {
	// Set POSIX S_IFDIR, S_IFLNK, or S_IFREG alongside permission bits.
	perm := uint32(fm.Perm())
	if fm.IsDir() {
		return 0o040000 | perm
	}
	if fm&fs.ModeSymlink != 0 {
		return 0o120000 | perm
	}
	return 0o100000 | perm
}

// packWireDirents encodes Dirents as (dtype, len, name) records into dst.
func packWireDirents(dst []byte, entries []Dirent) int {
	// Pack each entry that fits within WireMaxPageData.
	off := 0
	for _, ent := range entries {
		if len(ent.Name) == 0 || len(ent.Name) > 255 {
			continue
		}
		if off+2+len(ent.Name) > len(dst) {
			break
		}
		dtype := byte(8) // DT_REG
		if ent.IsDir {
			dtype = 4 // DT_DIR
		} else if ent.IsSymlink {
			dtype = 10 // DT_LNK
		}
		dst[off] = dtype
		dst[off+1] = byte(len(ent.Name)) //nolint:gosec // len(ent.Name) <= 255 checked above
		copy(dst[off+2:], ent.Name)
		off += 2 + len(ent.Name)
	}
	return off
}
