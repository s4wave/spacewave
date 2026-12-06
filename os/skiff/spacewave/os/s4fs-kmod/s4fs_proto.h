/* SPDX-License-Identifier: Apache-2.0 */
/*
 * s4fs_proto.h - Shared kernel/userspace wire protocol for s4fs.
 * Matches db/unixfs/s4fs/S4FSProtocol.tla and db/unixfs/s4fs/protocol.go.
 */
#ifndef _S4FS_PROTO_H
#define _S4FS_PROTO_H

#include <linux/types.h>

#define S4FS_ROOT_INO       1ULL
#define S4FS_MAX_NAME       256
#define S4FS_MAX_PAGE_DATA  4096

#define S4FS_OP_LOOKUP      1
#define S4FS_OP_GETATTR     2
#define S4FS_OP_READDIR     3
#define S4FS_OP_READPAGE    4

#define S4FS_FLAG_CACHEABLE 0x1

struct s4fs_req {
	__u64 id;
	__u64 gen;
	__u64 inode;
	__u64 offset;
	__u32 op;
	__u32 size;
	__u32 name_len;
	__u32 reserved;
	char  name[S4FS_MAX_NAME];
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
