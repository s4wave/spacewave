package unixfs_s4fs

import (
	"encoding/binary"
	"errors"
	"io/fs"
	"math"
	"time"
)

const (
	// maxErrno is the kernel's MAX_ERRNO, the largest error a reply can carry.
	maxErrno = 4095
	// WireMaxName matches S4FS_MAX_NAME in s4fs_proto.h.
	WireMaxName = 256
	// WireMaxPageData matches S4FS_MAX_PAGE_DATA in s4fs_proto.h (128 KiB).
	WireMaxPageData = 131072
	// wireReqHeader is the offset of name in struct s4fs_req.
	wireReqHeader = 56
	// direntHeader is the size of a directory entry record without its name.
	direntHeader = 2
	// wireRespHeader is the offset of data in struct s4fs_resp.
	wireRespHeader = 80
	// WireReqSize is the exact byte size of struct s4fs_req.
	WireReqSize = wireReqHeader + WireMaxName + WireMaxPageData
	// WireRespSize is the exact byte size of struct s4fs_resp.
	WireRespSize = wireRespHeader + WireMaxPageData
	// WireFlagCacheable matches S4FS_FLAG_CACHEABLE in s4fs_proto.h.
	WireFlagCacheable uint32 = 0x1
	// WireFlagMore matches S4FS_FLAG_MORE in s4fs_proto.h: the directory has
	// entries after the ones in this reply.
	WireFlagMore uint32 = 0x4
)

// DecodeWireRequest decodes a struct s4fs_req frame from buf. A frame with an
// invalid field returns its ID and Gen without an operation, so the server can
// still answer the waiting kernel caller.
func DecodeWireRequest(buf []byte) (Request, error) {
	// Validate buffer length before decoding fixed fields.
	if len(buf) < WireReqSize {
		return Request{}, errors.New("s4fs: short wire request")
	}
	nameLen := min(int(binary.LittleEndian.Uint32(buf[40:44])), WireMaxName)
	dataLen := min(int(binary.LittleEndian.Uint32(buf[36:40])), WireMaxPageData)
	req := Request{
		ID:  binary.LittleEndian.Uint64(buf[0:8]),
		Gen: binary.LittleEndian.Uint64(buf[8:16]),
	}
	rawOp := binary.LittleEndian.Uint32(buf[32:36])
	if rawOp > math.MaxUint8 {
		return req, errors.New("s4fs: invalid wire op")
	}
	rawOff := binary.LittleEndian.Uint64(buf[24:32])
	if rawOff > math.MaxInt64 {
		return req, errors.New("s4fs: offset overflow")
	}

	// Read the operation's fields.
	req.Op = Op(rawOp)
	req.Inode = binary.LittleEndian.Uint64(buf[16:24])
	req.Offset = int64(rawOff)
	req.Size = binary.LittleEndian.Uint32(buf[36:40])
	req.Mode = fs.FileMode(binary.LittleEndian.Uint32(buf[44:48])) & fs.ModePerm
	if ns := int64(binary.LittleEndian.Uint64(buf[48:56])); ns != 0 { //nolint:gosec // the field is a signed time
		req.Mtime = time.Unix(0, ns)
	}
	req.Name = string(buf[wireReqHeader : wireReqHeader+nameLen])

	// Copy the payload, because the kernel reuses the frame.
	if (req.Op == OpWritePage || req.Op == OpRename || req.Op == OpSymlink) && dataLen > 0 {
		const at = wireReqHeader + WireMaxName
		req.Data = make([]byte, dataLen)
		copy(req.Data, buf[at:at+dataLen])
	}
	return req, nil
}

// EncodeWireResponse encodes resp into a struct s4fs_resp frame in dst.
func EncodeWireResponse(dst []byte, resp Response) error {
	// Validate output buffer size and zero the fixed header.
	if len(dst) < WireRespSize {
		return errors.New("s4fs: short wire response buffer")
	}
	clear(dst[:wireRespHeader])

	// Write the caller's request and its result.
	binary.LittleEndian.PutUint64(dst[0:8], resp.ID)
	binary.LittleEndian.PutUint64(dst[8:16], resp.Gen)
	errVal := resp.Err
	if errVal < 0 || errVal > maxErrno {
		errVal = ErrIO
	}
	binary.LittleEndian.PutUint32(dst[16:20], uint32(errVal)) //nolint:gosec // checked above
	var flags uint32
	if resp.Cacheable {
		flags |= WireFlagCacheable
	}

	// Write the attributes and versions.
	binary.LittleEndian.PutUint64(dst[24:32], resp.Inode)
	binary.LittleEndian.PutUint32(dst[32:36], encodeLinuxMode(resp.Mode))
	binary.LittleEndian.PutUint64(dst[40:48], resp.Size)
	binary.LittleEndian.PutUint64(dst[48:56], resp.Version)
	binary.LittleEndian.PutUint64(dst[56:64], resp.ParentVersion)
	if !resp.Mtime.IsZero() {
		binary.LittleEndian.PutUint64(dst[64:72], uint64(resp.Mtime.UnixNano())) //nolint:gosec // the field is a signed time
	}
	binary.LittleEndian.PutUint64(dst[72:80], resp.Lost)

	// Pack either directory entries or page data into the trailing payload.
	var n int
	payload := dst[wireRespHeader : wireRespHeader+WireMaxPageData]
	if len(resp.Entries) > 0 {
		var more bool
		n, more = packWireDirents(payload, resp.Entries)
		if more {
			flags |= WireFlagMore
		}
	} else {
		n = copy(payload, resp.Data)
	}
	binary.LittleEndian.PutUint32(dst[36:40], uint32(n)) //nolint:gosec // n <= WireMaxPageData
	binary.LittleEndian.PutUint32(dst[20:24], flags)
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

// packWireDirents encodes entries as (dtype, len, name) records into dst. It
// returns the bytes written and whether entries were left out for want of room.
// Every name must be shorter than WireMaxName.
func packWireDirents(dst []byte, entries []Dirent) (int, bool) {
	// Pack each entry that fits within WireMaxPageData.
	off := 0
	for _, ent := range entries {
		if off+direntHeader+len(ent.Name) > len(dst) {
			return off, true
		}
		dtype := byte(8) // DT_REG
		if ent.IsDir {
			dtype = 4 // DT_DIR
		} else if ent.IsSymlink {
			dtype = 10 // DT_LNK
		}
		dst[off] = dtype
		dst[off+1] = byte(len(ent.Name)) //nolint:gosec // names are shorter than WireMaxName
		copy(dst[off+direntHeader:], ent.Name)
		off += direntHeader + len(ent.Name)
	}
	return off, false
}
