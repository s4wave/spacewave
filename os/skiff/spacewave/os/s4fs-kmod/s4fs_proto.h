/* SPDX-License-Identifier: GPL-2.0 OR Apache-2.0 */
/*
 * s4fs_proto.h - Shared kernel/userspace wire protocol for high-performance
 * read/write s4fs. Matches db/unixfs/s4fs/S4FSProtocol.tla and protocol.go.
 */
#ifndef _S4FS_PROTO_H
#define _S4FS_PROTO_H

#include <linux/ioctl.h>
#include <linux/types.h>

#define S4FS_ROOT_INO       1ULL
#define S4FS_MAX_NAME       256
#define S4FS_MAX_PAGE_DATA  131072

#define S4FS_RING_SLOTS       32
#define S4FS_RING_MASK        (S4FS_RING_SLOTS - 1)
#define S4FS_RING_MAGIC       0x53345247U /* "S4RG" */
#define S4FS_RING_VERSION     2U
#define S4FS_RING_FLAG_CLOSED 0x1U

#define S4FS_IOC_MAGIC              'S'
#define S4FS_IOC_RING_SETUP         _IOR(S4FS_IOC_MAGIC, 1, __u64)
#define S4FS_IOC_RING_KICK          _IO(S4FS_IOC_MAGIC, 2)
#define S4FS_IOC_SET_BACKING_FD     _IOW(S4FS_IOC_MAGIC, 3, __s32)
#define S4FS_IOC_SET_EXTENT         _IOW(S4FS_IOC_MAGIC, 4, struct s4fs_extent_arg)
#define S4FS_IOC_INVALIDATE_EXTENTS _IOW(S4FS_IOC_MAGIC, 5, __u64)
#define S4FS_IOC_STATS              _IOR(S4FS_IOC_MAGIC, 6, struct s4fs_stats)

#define S4FS_EXTENT_FLAG_VERIFY_SHA256 0x1U
#define S4FS_EXTENT_FLAG_ZSTD          0x2U

#define S4FS_OP_LOOKUP      1
#define S4FS_OP_GETATTR     2
#define S4FS_OP_READDIR     3
#define S4FS_OP_READPAGE    4
#define S4FS_OP_WRITEPAGE   5
#define S4FS_OP_FSYNC       6
#define S4FS_OP_CREATE      7
#define S4FS_OP_MKDIR       8
#define S4FS_OP_UNLINK      9
#define S4FS_OP_TRUNCATE    10
#define S4FS_OP_READLINK    11
#define S4FS_OP_RENAME      12
#define S4FS_OP_SYMLINK     13
#define S4FS_OP_SETATTR     14
/* Stores the writes of one file the server still buffers. */
#define S4FS_OP_FLUSH       15

/* Attributes S4FS_OP_SETATTR stores, in s4fs_req.size. */
#define S4FS_SETATTR_MODE   0x1
#define S4FS_SETATTR_MTIME  0x2

#define S4FS_FLAG_CACHEABLE 0x1
#define S4FS_FLAG_DURABLE   0x2
/* The directory has entries after the ones in this S4FS_OP_READDIR reply. */
#define S4FS_FLAG_MORE      0x4

struct s4fs_req {
	__u64 id;
	__u64 gen;
	__u64 inode;
	__u64 offset;
	__u32 op;
	__u32 size;
	__u32 name_len; /* of name, which S4FS_OP_READDIR lists after */
	__u32 mode;
	__s64 mtime_ns; /* modification time to store, 0 for the server's clock */
	char  name[S4FS_MAX_NAME];
	__u8  data[S4FS_MAX_PAGE_DATA];
};

struct s4fs_resp_hdr {
	__u64 id;
	__u64 gen;
	__s32 err;
	__u32 flags;
	__u64 inode;
	__u32 mode;
	__u32 data_len;
	/* the file's length */
	__u64 size;
	/*
	 * Names the content of inode, 0 when unknown. Equal versions mean equal
	 * content, and a directory's version covers everything below it.
	 */
	__u64 version;
	/* version of the directory a lookup read, also when the entry is absent */
	__u64 parent_version;
	__s64 mtime_ns;
	/*
	 * How many times the server could not store writes it had accepted for inode.
	 * Set in replies to S4FS_OP_LOOKUP, _CREATE, _WRITEPAGE, _FSYNC and _FLUSH.
	 */
	__u64 lost;
};

struct s4fs_resp {
	struct s4fs_resp_hdr hdr;
	__u8 data[S4FS_MAX_PAGE_DATA];
};

struct s4fs_ring_hdr {
	__u32 magic;
	__u32 version;
	__u32 slots;
	__u32 flags;
	__u64 gen;
	__u32 sq_head;
	__u32 sq_tail;
	__u32 cq_head;
	__u32 cq_tail;
	__u64 sq_submitted;
	__u64 cq_completed;
	/*
	 * Raised by the server before any reply reads a changed tree. What the
	 * kernel validated at the current epoch still holds. S4FSFreshness.tla
	 * models it.
	 */
	__u64 epoch;
};

struct s4fs_ring {
	struct s4fs_ring_hdr hdr;
	struct s4fs_req sq[S4FS_RING_SLOTS];
	struct s4fs_resp cq[S4FS_RING_SLOTS];
};

struct s4fs_extent_arg {
	__u64 inode;
	__u64 file_offset;
	__u64 disk_offset;
	__u32 length;
	__u32 flags;
	__u64 pin_gen;
	__u8  expected_hash[32];
};

struct s4fs_stats {
	__u64 ring_requests;
	__u64 ring_readpages;
	__u64 direct_bio_hits;
	__u64 direct_bio_bytes;
	__u64 direct_bio_hash_errors;
	__u64 active_extents;
};

#endif /* _S4FS_PROTO_H */
