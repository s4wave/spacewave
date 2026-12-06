/* SPDX-License-Identifier: GPL-2.0 OR Apache-2.0 */
/*
 * s4fs_proto.h - Shared kernel/userspace wire protocol for high-performance
 * read/write s4fs. Matches db/unixfs/s4fs/S4FSProtocol.tla and protocol.go.
 */
#ifndef _S4FS_PROTO_H
#define _S4FS_PROTO_H

#include <linux/types.h>

#define S4FS_ROOT_INO       1ULL
#define S4FS_MAX_NAME       256
#define S4FS_MAX_PAGE_DATA  131072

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

#define S4FS_FLAG_CACHEABLE 0x1
#define S4FS_FLAG_DURABLE   0x2

struct s4fs_req {
	__u64 id;
	__u64 gen;
	__u64 inode;
	__u64 offset;
	__u32 op;
	__u32 size;
	__u32 name_len;
	__u32 mode;
	char  name[S4FS_MAX_NAME];
	__u8  data[S4FS_MAX_PAGE_DATA];
};

struct s4fs_resp {
	__u64 id;
	__u64 gen;
	__s32 err;
	__u32 flags;
	__u64 inode;
	__u32 mode;
	__u32 data_len;
	__u64 size;
	__u8  data[S4FS_MAX_PAGE_DATA];
};

#endif /* _S4FS_PROTO_H */
