// SPDX-License-Identifier: GPL-2.0
/*
 * s4fs.c - High-performance multi-mount read/write page-cache-backed Linux
 * kernel filesystem for Spacewave OS.
 *
 * Implements the kernel side of db/unixfs/s4fs/S4FSProtocol.tla and
 * S4FSFreshness.tla:
 *   - Per-mount /dev/s4fs channel passed via mount option "-o fd=<N>", so /
 *     (read-only), /data (read/write), and any number of containers run
 *     concurrently with independent queues and zero shared global lock.
 *   - Requests travel through a shared-memory ring per mount, with epoll
 *     (.poll) support. A request copies its payload between the caller's pages
 *     and the ring and allocates nothing.
 *   - Disconnect draining: closing /dev/s4fs immediately wakes every pending
 *     kernel waiter (read, writeback, or fsync) with -EIO.
 *   - Fresh reads: an open that starts after the server serves a change made
 *     outside the mount sees it. While the tree stands still, opens need no
 *     request.
 *   - Full VFS directory, file, and symlink ops.
 */
#include <crypto/hash.h>
#include <linux/backing-dev.h>
#include <linux/bio.h>
#include <linux/blkdev.h>
#include <linux/file.h>
#include <linux/fs.h>
#include <linux/fs_context.h>
#include <linux/fs_parser.h>
#include <linux/init.h>
#include <linux/list.h>
#include <linux/miscdevice.h>
#include <linux/mm.h>
#include <linux/module.h>
#include <linux/mutex.h>
#include <linux/namei.h>
#include <linux/pagemap.h>
#include <linux/poll.h>
#include <linux/rcupdate.h>
#include <linux/refcount.h>
#include <linux/rwsem.h>
#include <linux/seqlock.h>
#include <linux/slab.h>
#include <linux/spinlock.h>
#include <linux/uaccess.h>
#include <linux/uio.h>
#include <linux/version.h>
#include <linux/vmalloc.h>
#include <linux/wait.h>
#include <linux/writeback.h>

#include "s4fs_proto.h"

#if BITS_PER_LONG != 64
#error "s4fs keeps 64-bit versions in dentries and copies folios by address"
#endif

#define S4FS_MAGIC 0x53344653 /* "S4FS" */

/* Folios one read or write request carries at most. */
#define S4FS_MAX_BATCH 32

/*
 * s4fs_call is one request and its reply. It lives on the caller's stack: the
 * server's reply finds it in chan->inflight, and s4fs_submit returns only once
 * nothing else refers to it.
 */
struct s4fs_call {
	/* The request. */
	u32 op;
	u32 size;	/* bytes wanted, or attributes to set; else the payload's */
	u64 inode;
	u64 offset;
	u32 mode;
	struct timespec64 mtime;
	const struct qstr *name;
	/* Payload the request sends, or memory its reply's data goes to. */
	const struct kvec *vec;
	unsigned int nvec;

	/* The reply. */
	struct s4fs_resp_hdr resp;
	u32 len;	/* data bytes in vec */
	u64 epoch;	/* the epoch before the request was sent */
	u64 changes;	/* chan->changes before the request was sent */
	int err;

	/* Owned by s4fs_submit. */
	struct list_head list;
	struct completion done;
	u64 id;
};

struct s4fs_extent_entry {
	struct list_head list;
	struct s4fs_extent_arg arg;
};

struct s4fs_channel {
	refcount_t refcnt;
	spinlock_t lock;	/* guards ready, next_id and inflight */
	spinlock_t ext_lock;
	struct mutex sq_mutex;	/* orders submissions */
	struct mutex cq_mutex;	/* orders completions */
	bool ready;
	fl_owner_t owner;
	u64 gen;
	u64 next_id;
	struct s4fs_ring *ring;	/* set once, by S4FS_IOC_RING_SETUP */
	size_t ring_size;
	struct file *backing_file;
	struct crypto_shash *sha256_tfm;
	struct list_head extents;
	atomic64_t active_extents;
	atomic64_t ring_requests;
	atomic64_t ring_readpages;
	atomic64_t direct_bio_hits;
	atomic64_t direct_bio_bytes;
	atomic64_t direct_bio_hash_errors;
	atomic64_t changes;	/* numbers the changes made in this mount */
	struct list_head inflight;
	wait_queue_head_t poll_wq;	/* the server waiting for requests */
	wait_queue_head_t ring_wq;	/* callers waiting for the ring or a slot */
};

/*
 * s4fs_inode adds what the kernel knows about an entry's content. In
 * S4FSFreshness.tla, version is cVer (or rTok for a directory), under is cTok
 * and epoch is rEpoch.
 */
struct s4fs_inode {
	/* Serializes applying replies. Taken before a file's inode lock. */
	struct mutex refresh;
	/*
	 * Held shared while dirty pages are sent, and exclusively while a truncate
	 * cuts the stored file and then the cached one. Taken after the inode lock
	 * and before any folio lock.
	 */
	struct rw_semaphore cut;
	/* Guards the fields below. */
	seqlock_t lock;
	/* The content the cached pages and attributes belong to, 0 when unknown. */
	u64 version;
	/* The directory version the entry had version under, 0 when unknown. */
	u64 under;
	/* The latest epoch at which the entry was known to have version. */
	u64 epoch;
	/* The attributes belong to version. */
	bool attrs;
	/* A page of another version was cached since version was cleared. */
	bool mixed;
	/* Counts the writes the server accepted. */
	atomic64_t written;
	/* The count of accepted writes known to be stored. */
	u64 stored;
	/*
	 * The server's count of accepted writes it could not store, as every open
	 * file of the inode was told. It starts from the reply that made the inode.
	 */
	s64 lost;
	/* The number in chan->changes of the last write or setattr here. */
	atomic64_t changed;
	struct inode vfs_inode;
};

static inline struct s4fs_inode *S4FS_I(const struct inode *inode)
{
	return container_of(inode, struct s4fs_inode, vfs_inode);
}

struct s4fs_fs_ctx {
	int fd;
};

enum s4fs_param {
	Opt_fd,
};

static const struct fs_parameter_spec s4fs_fs_parameters[] = {
	fsparam_u32("fd", Opt_fd),
	{}
};

static void s4fs_chan_get(struct s4fs_channel *chan)
{
	refcount_inc(&chan->refcnt);
}

static void s4fs_extents_clear(struct s4fs_channel *chan, u64 target_ino)
{
	struct s4fs_extent_entry *e, *tmp;
	unsigned long flags;
	LIST_HEAD(dead);

	spin_lock_irqsave(&chan->ext_lock, flags);
	list_for_each_entry_safe(e, tmp, &chan->extents, list) {
		if (target_ino == 0 || e->arg.inode == target_ino) {
			list_move(&e->list, &dead);
			atomic64_dec(&chan->active_extents);
		}
	}
	spin_unlock_irqrestore(&chan->ext_lock, flags);

	list_for_each_entry_safe(e, tmp, &dead, list) {
		list_del(&e->list);
		kfree(e);
	}
}

static void s4fs_chan_put(struct s4fs_channel *chan)
{
	if (chan && refcount_dec_and_test(&chan->refcnt)) {
		s4fs_extents_clear(chan, 0);
		if (chan->backing_file)
			fput(chan->backing_file);
		if (chan->sha256_tfm)
			crypto_free_shash(chan->sha256_tfm);
		if (chan->ring)
			vfree(chan->ring);
		kfree(chan);
	}
}

static void s4fs_chan_drain(struct s4fs_channel *chan)
{
	struct s4fs_call *call, *tmp;
	unsigned long flags;

	spin_lock_irqsave(&chan->lock, flags);
	WRITE_ONCE(chan->ready, false);
	if (chan->ring)
		WRITE_ONCE(chan->ring->hdr.flags,
			   READ_ONCE(chan->ring->hdr.flags) | S4FS_RING_FLAG_CLOSED);
	list_for_each_entry_safe(call, tmp, &chan->inflight, list) {
		list_del_init(&call->list);
		call->err = -EIO;
		complete(&call->done);
	}
	spin_unlock_irqrestore(&chan->lock, flags);
	s4fs_extents_clear(chan, 0);
	wake_up_interruptible_all(&chan->poll_wq);
	wake_up_all(&chan->ring_wq);
}

static int s4fs_bio_read_buf(struct file *backing, u64 disk_off, void *buf, u32 len)
{
	struct inode *bi = file_inode(backing);
	loff_t pos = disk_off;
	ssize_t n;

	/* Use direct block-layer bio when backing is a sector-aligned block device. */
	if (S_ISBLK(bi->i_mode) && (disk_off & 511) == 0 && (len & 511) == 0 && len > 0) {
		unsigned int nr_pages = (len + PAGE_SIZE - 1) >> PAGE_SHIFT;
		struct page **pages;
		struct bio *bio;
		unsigned int i;
		u32 remain = len, off = 0;
		int err;

		pages = kcalloc(nr_pages, sizeof(*pages), GFP_KERNEL);
		if (!pages)
			return -ENOMEM;
		bio = bio_alloc(I_BDEV(backing->f_mapping->host), nr_pages, REQ_OP_READ, GFP_KERNEL);
		if (!bio) {
			kfree(pages);
			return -ENOMEM;
		}
		bio->bi_iter.bi_sector = disk_off >> 9;

		for (i = 0; i < nr_pages; i++) {
			u32 chunk = min_t(u32, remain, PAGE_SIZE);

			pages[i] = alloc_page(GFP_KERNEL);
			if (!pages[i]) {
				err = -ENOMEM;
				goto out_bio;
			}
			if (bio_add_page(bio, pages[i], chunk, 0) != chunk) {
				err = -EIO;
				goto out_bio;
			}
			remain -= chunk;
		}

		err = submit_bio_wait(bio);
		if (!err) {
			remain = len;
			for (i = 0; i < nr_pages; i++) {
				u32 chunk = min_t(u32, remain, PAGE_SIZE);
				void *kaddr = kmap_local_page(pages[i]);

				memcpy((u8 *)buf + off, kaddr, chunk);
				kunmap_local(kaddr);
				off += chunk;
				remain -= chunk;
			}
		}
out_bio:
		bio_put(bio);
		for (i = 0; i < nr_pages; i++) {
			if (pages[i])
				__free_page(pages[i]);
		}
		kfree(pages);
		return err;
	}

	/* File-backed fallback still executes 100% inside the kernel. */
	n = kernel_read(backing, buf, len, &pos);
	if (n < 0)
		return (int)n;
	if ((u32)n < len)
		return -EIO;
	return 0;
}

static int s4fs_try_direct_read(struct s4fs_channel *chan, u64 ino, u64 file_off,
				void *dst, u32 want, u32 *out_len)
{
	struct s4fs_extent_arg ext;
	struct s4fs_extent_entry *e;
	struct file *backing = NULL;
	unsigned long flags;
	bool found = false;
	u8 *ext_buf;
	u32 slice_off, slice_len;
	int err;

	if (!chan || atomic64_read(&chan->active_extents) == 0)
		return -ENOENT;

	spin_lock_irqsave(&chan->ext_lock, flags);
	if (chan->backing_file) {
		list_for_each_entry(e, &chan->extents, list) {
			if (e->arg.inode == ino &&
			    file_off >= e->arg.file_offset &&
			    file_off < e->arg.file_offset + e->arg.length) {
				ext = e->arg;
				backing = get_file(chan->backing_file);
				found = true;
				break;
			}
		}
	}
	spin_unlock_irqrestore(&chan->ext_lock, flags);

	if (!found)
		return -ENOENT;
	if (ext.length == 0 || ext.length > S4FS_MAX_PAGE_DATA) {
		fput(backing);
		return -EIO;
	}

	ext_buf = kvmalloc(ext.length, GFP_KERNEL);
	if (!ext_buf) {
		fput(backing);
		return -ENOMEM;
	}

	err = s4fs_bio_read_buf(backing, ext.disk_offset, ext_buf, ext.length);
	fput(backing);
	if (err) {
		kvfree(ext_buf);
		return err;
	}

	if (ext.flags & S4FS_EXTENT_FLAG_VERIFY_SHA256) {
		u8 digest[32];

		if (!chan->sha256_tfm) {
			kvfree(ext_buf);
			return -EIO;
		}
		{
			SHASH_DESC_ON_STACK(desc, chan->sha256_tfm);
			desc->tfm = chan->sha256_tfm;
			err = crypto_shash_digest(desc, ext_buf, ext.length, digest);
		}
		if (err || memcmp(digest, ext.expected_hash, 32) != 0) {
			atomic64_inc(&chan->direct_bio_hash_errors);
			kvfree(ext_buf);
			return -EIO;
		}
	}

	slice_off = (u32)(file_off - ext.file_offset);
	slice_len = min_t(u32, want, ext.length - slice_off);
	memcpy(dst, ext_buf + slice_off, slice_len);
	kvfree(ext_buf);

	*out_len = slice_len;
	atomic64_inc(&chan->direct_bio_hits);
	atomic64_add(slice_len, &chan->direct_bio_bytes);
	return 0;
}

/* s4fs_sends reports whether an operation's vec is a payload it sends. */
static bool s4fs_sends(u32 op)
{
	return op == S4FS_OP_WRITEPAGE || op == S4FS_OP_RENAME || op == S4FS_OP_SYMLINK;
}

/* s4fs_ring_has_slot reports whether the ring runs and can take a request. */
static bool s4fs_ring_has_slot(struct s4fs_channel *chan)
{
	struct s4fs_ring *ring = smp_load_acquire(&chan->ring);

	return ring && READ_ONCE(ring->hdr.sq_tail) - smp_load_acquire(&ring->hdr.sq_head) <
			       S4FS_RING_SLOTS;
}

/* s4fs_epoch returns the server's change epoch, 0 before the server started. */
static u64 s4fs_epoch(struct super_block *sb)
{
	struct s4fs_channel *chan = sb->s_fs_info;
	struct s4fs_ring *ring = smp_load_acquire(&chan->ring);

	return ring ? smp_load_acquire(&ring->hdr.epoch) : 0;
}

/* s4fs_fill_slot writes call into the submission slot. */
static void s4fs_fill_slot(struct s4fs_channel *chan, struct s4fs_req *slot,
			   const struct s4fs_call *call)
{
	unsigned int i;
	u32 off = 0;

	slot->id = call->id;
	slot->gen = chan->gen;
	slot->inode = call->inode;
	slot->offset = call->offset;
	slot->op = call->op;
	slot->mode = call->mode;
	slot->mtime_ns = timespec64_to_ns(&call->mtime);
	slot->name_len = call->name ? call->name->len : 0;
	if (call->name)
		memcpy(slot->name, call->name->name, call->name->len);
	if (s4fs_sends(call->op)) {
		for (i = 0; i < call->nvec; i++) {
			u32 n = min_t(size_t, call->vec[i].iov_len, S4FS_MAX_PAGE_DATA - off);

			memcpy(slot->data + off, call->vec[i].iov_base, n);
			off += n;
		}
		slot->size = off;
	} else {
		slot->size = call->size;
	}
}

/*
 * s4fs_killable reports whether a fatal signal may end the wait for call. The
 * pages of a write can belong to another process, which a killed one must not
 * cost its data. The server's own process always stops waiting, because it
 * would wait for itself.
 */
static bool s4fs_killable(struct s4fs_channel *chan, const struct s4fs_call *call)
{
	return call->op != S4FS_OP_WRITEPAGE || current->files == chan->owner;
}

/*
 * s4fs_submit sends call to the server and waits for the reply. It returns the
 * reply's error, or -EINTR when a fatal signal ended a wait it may end.
 */
static int s4fs_submit(struct super_block *sb, struct s4fs_call *call)
{
	struct s4fs_channel *chan = sb->s_fs_info;
	struct s4fs_ring *ring;
	unsigned long flags;
	bool killable;
	int err = 0;
	u32 tail;

	if (!chan)
		return -EIO;
	if (call->name && call->name->len >= S4FS_MAX_NAME)
		return -ENAMETOOLONG;
	init_completion(&call->done);
	call->changes = atomic64_read(&chan->changes);
	killable = s4fs_killable(chan, call);
	if (!killable)
		mutex_lock(&chan->sq_mutex);
	else if (mutex_lock_killable(&chan->sq_mutex))
		return -EINTR;

	/*
	 * Wait until the server started the ring and it has a free slot (bounded
	 * ring backpressure per S4FSProtocol.tla).
	 */
	if (killable)
		err = wait_event_killable(chan->ring_wq, !READ_ONCE(chan->ready) ||
							 s4fs_ring_has_slot(chan)) ? -EINTR : 0;
	else
		wait_event(chan->ring_wq,
			   !READ_ONCE(chan->ready) || s4fs_ring_has_slot(chan));
	if (err) {
		mutex_unlock(&chan->sq_mutex);
		return err;
	}

	spin_lock_irqsave(&chan->lock, flags);
	if (!chan->ready) {
		spin_unlock_irqrestore(&chan->lock, flags);
		mutex_unlock(&chan->sq_mutex);
		return -EIO;
	}
	call->id = ++chan->next_id;
	list_add_tail(&call->list, &chan->inflight);
	spin_unlock_irqrestore(&chan->lock, flags);

	ring = chan->ring;
	call->epoch = s4fs_epoch(sb);
	tail = READ_ONCE(ring->hdr.sq_tail);
	s4fs_fill_slot(chan, &ring->sq[tail & S4FS_RING_MASK], call);
	ring->hdr.sq_submitted++;
	atomic64_inc(&chan->ring_requests);
	if (call->op == S4FS_OP_READPAGE)
		atomic64_inc(&chan->ring_readpages);
	smp_store_release(&ring->hdr.sq_tail, tail + 1);
	mutex_unlock(&chan->sq_mutex);
	wake_up_interruptible(&chan->poll_wq);

	if (killable)
		err = wait_for_completion_killable(&call->done) ? -EINTR : 0;
	else
		wait_for_completion(&call->done);
	if (err) {
		bool pending;

		spin_lock_irqsave(&chan->lock, flags);
		pending = !list_empty(&call->list);
		list_del_init(&call->list);
		spin_unlock_irqrestore(&chan->lock, flags);
		if (pending)
			return err;
		/* The reply is being copied into call. */
		wait_for_completion(&call->done);
	}
	return call->err;
}

/* s4fs_complete hands the reply in a completion slot to its caller. */
static void s4fs_complete(struct s4fs_channel *chan, const struct s4fs_resp *slot)
{
	struct s4fs_call *call = NULL, *c;
	struct s4fs_resp_hdr resp;
	unsigned long flags;
	unsigned int i;

	/* The server can write the slot, so check a private copy. */
	memcpy(&resp, &slot->hdr, sizeof(resp));
	resp.data_len = min_t(u32, resp.data_len, S4FS_MAX_PAGE_DATA);

	spin_lock_irqsave(&chan->lock, flags);
	if (chan->ready && resp.gen == chan->gen) {
		list_for_each_entry(c, &chan->inflight, list) {
			if (c->id == resp.id) {
				call = c;
				list_del_init(&call->list);
				break;
			}
		}
	}
	spin_unlock_irqrestore(&chan->lock, flags);
	if (!call)
		return;

	call->resp = resp;
	call->len = 0;
	if (!s4fs_sends(call->op)) {
		for (i = 0; i < call->nvec && call->len < resp.data_len; i++) {
			u32 n = min_t(size_t, call->vec[i].iov_len, resp.data_len - call->len);

			memcpy(call->vec[i].iov_base, slot->data + call->len, n);
			call->len += n;
		}
	}
	/* An error the kernel cannot return is still one. */
	if (!resp.err)
		call->err = 0;
	else if (resp.err > 0 && resp.err <= MAX_ERRNO)
		call->err = -resp.err;
	else
		call->err = -EIO;
	complete(&call->done);
}

static int s4fs_dev_open(struct inode *inode, struct file *file)
{
	struct s4fs_channel *chan;

	chan = kzalloc(sizeof(*chan), GFP_KERNEL);
	if (!chan)
		return -ENOMEM;

	refcount_set(&chan->refcnt, 1);
	spin_lock_init(&chan->lock);
	spin_lock_init(&chan->ext_lock);
	mutex_init(&chan->sq_mutex);
	mutex_init(&chan->cq_mutex);
	INIT_LIST_HEAD(&chan->extents);
	INIT_LIST_HEAD(&chan->inflight);
	init_waitqueue_head(&chan->poll_wq);
	init_waitqueue_head(&chan->ring_wq);
	chan->gen = 1;
	chan->owner = current->files;
	chan->ready = true;

	file->private_data = chan;
	return 0;
}

static int s4fs_dev_flush(struct file *file, fl_owner_t id)
{
	struct s4fs_channel *chan = file->private_data;

	if (chan && id == chan->owner)
		s4fs_chan_drain(chan);
	return 0;
}

static int s4fs_dev_release(struct inode *inode, struct file *file)
{
	struct s4fs_channel *chan = file->private_data;

	if (chan) {
		s4fs_chan_drain(chan);
		s4fs_chan_put(chan);
		file->private_data = NULL;
	}
	return 0;
}

static __poll_t s4fs_dev_poll(struct file *file, poll_table *wait)
{
	struct s4fs_channel *chan = file->private_data;
	struct s4fs_ring *ring;

	if (!chan)
		return EPOLLERR;

	poll_wait(file, &chan->poll_wq, wait);
	ring = smp_load_acquire(&chan->ring);
	if (!READ_ONCE(chan->ready) ||
	    (ring && smp_load_acquire(&ring->hdr.sq_tail) != READ_ONCE(ring->hdr.sq_head)))
		return EPOLLIN | EPOLLRDNORM;
	return 0;
}

static int s4fs_dev_mmap(struct file *file, struct vm_area_struct *vma)
{
	struct s4fs_channel *chan = file->private_data;
	unsigned long len = vma->vm_end - vma->vm_start;
	struct s4fs_ring *ring;

	if (!chan)
		return -EINVAL;
	ring = smp_load_acquire(&chan->ring);
	if (!ring || vma->vm_pgoff != 0 || len > chan->ring_size)
		return -EINVAL;
	return remap_vmalloc_range(vma, ring, 0);
}

/* s4fs_ring_setup allocates the channel's ring, once, and returns its size. */
static int s4fs_ring_setup(struct s4fs_channel *chan, void __user *arg)
{
	size_t sz = PAGE_ALIGN(sizeof(struct s4fs_ring));
	__u64 out_sz = sz;
	struct s4fs_ring *ring;
	unsigned long flags;

	ring = vmalloc_user(sz);
	if (!ring)
		return -ENOMEM;
	ring->hdr.magic = S4FS_RING_MAGIC;
	ring->hdr.version = S4FS_RING_VERSION;
	ring->hdr.slots = S4FS_RING_SLOTS;
	ring->hdr.gen = chan->gen;

	/* Requests that arrived before the server wait for the ring. */
	spin_lock_irqsave(&chan->lock, flags);
	if (!chan->ring) {
		chan->ring_size = sz;
		smp_store_release(&chan->ring, ring);
		ring = NULL;
	}
	spin_unlock_irqrestore(&chan->lock, flags);
	vfree(ring);
	wake_up_all(&chan->ring_wq);
	return copy_to_user(arg, &out_sz, sizeof(out_sz)) ? -EFAULT : 0;
}

/* s4fs_ring_kick completes the requests the server answered. */
static int s4fs_ring_kick(struct s4fs_channel *chan)
{
	struct s4fs_ring *ring = smp_load_acquire(&chan->ring);
	u32 head, tail;

	if (!ring)
		return -EINVAL;
	mutex_lock(&chan->cq_mutex);
	head = READ_ONCE(ring->hdr.cq_head);
	tail = smp_load_acquire(&ring->hdr.cq_tail);
	if (tail - head > S4FS_RING_SLOTS) {
		mutex_unlock(&chan->cq_mutex);
		return -EINVAL;
	}
	for (; head != tail; head++) {
		s4fs_complete(chan, &ring->cq[head & S4FS_RING_MASK]);
		ring->hdr.cq_completed++;
	}
	smp_store_release(&ring->hdr.cq_head, head);
	mutex_unlock(&chan->cq_mutex);

	/* The server freed submission slots before it answered. */
	wake_up_all(&chan->ring_wq);
	return 0;
}

static long s4fs_dev_ioctl(struct file *file, unsigned int cmd, unsigned long arg)
{
	struct s4fs_channel *chan = file->private_data;
	unsigned long flags;

	if (!chan)
		return -EIO;

	switch (cmd) {
	case S4FS_IOC_RING_SETUP:
		return s4fs_ring_setup(chan, (void __user *)arg);
	case S4FS_IOC_RING_KICK:
		return s4fs_ring_kick(chan);
	case S4FS_IOC_SET_BACKING_FD: {
		__s32 fd;
		struct file *f, *old;

		if (copy_from_user(&fd, (void __user *)arg, sizeof(fd)))
			return -EFAULT;
		f = fget(fd);
		if (!f)
			return -EBADF;
		mutex_lock(&chan->sq_mutex);
		if (!chan->sha256_tfm) {
			struct crypto_shash *tfm = crypto_alloc_shash("sha256", 0, 0);
			if (!IS_ERR(tfm))
				chan->sha256_tfm = tfm;
		}
		spin_lock_irqsave(&chan->ext_lock, flags);
		old = chan->backing_file;
		chan->backing_file = f;
		spin_unlock_irqrestore(&chan->ext_lock, flags);
		mutex_unlock(&chan->sq_mutex);
		if (old)
			fput(old);
		return 0;
	}
	case S4FS_IOC_SET_EXTENT: {
		struct s4fs_extent_entry *entry;

		entry = kzalloc(sizeof(*entry), GFP_KERNEL);
		if (!entry)
			return -ENOMEM;
		if (copy_from_user(&entry->arg, (void __user *)arg, sizeof(entry->arg))) {
			kfree(entry);
			return -EFAULT;
		}
		if (entry->arg.length == 0 || entry->arg.length > S4FS_MAX_PAGE_DATA) {
			kfree(entry);
			return -EINVAL;
		}
		spin_lock_irqsave(&chan->ext_lock, flags);
		list_add_tail(&entry->list, &chan->extents);
		atomic64_inc(&chan->active_extents);
		spin_unlock_irqrestore(&chan->ext_lock, flags);
		return 0;
	}
	case S4FS_IOC_INVALIDATE_EXTENTS: {
		__u64 target_ino = 0;

		if (copy_from_user(&target_ino, (void __user *)arg, sizeof(target_ino)))
			return -EFAULT;
		s4fs_extents_clear(chan, target_ino);
		return 0;
	}
	case S4FS_IOC_STATS: {
		struct s4fs_stats st;

		st.ring_requests = atomic64_read(&chan->ring_requests);
		st.ring_readpages = atomic64_read(&chan->ring_readpages);
		st.direct_bio_hits = atomic64_read(&chan->direct_bio_hits);
		st.direct_bio_bytes = atomic64_read(&chan->direct_bio_bytes);
		st.direct_bio_hash_errors = atomic64_read(&chan->direct_bio_hash_errors);
		st.active_extents = atomic64_read(&chan->active_extents);
		if (copy_to_user((void __user *)arg, &st, sizeof(st)))
			return -EFAULT;
		return 0;
	}
	default:
		return -ENOTTY;
	}
}

static const struct file_operations s4fs_dev_fops = {
	.owner          = THIS_MODULE,
	.open           = s4fs_dev_open,
	.flush          = s4fs_dev_flush,
	.release        = s4fs_dev_release,
	.poll           = s4fs_dev_poll,
	.mmap           = s4fs_dev_mmap,
	.unlocked_ioctl = s4fs_dev_ioctl,
};

static struct miscdevice s4fs_misc = {
	.minor = MISC_DYNAMIC_MINOR,
	.name  = "s4fs",
	.fops  = &s4fs_dev_fops,
};

/*
 * Freshness. S4FSFreshness.tla models these functions: s4fs_dir_version and
 * s4fs_entry_fresh are RootHit and EntryHit, s4fs_saw_dir is RootStore,
 * s4fs_refresh is EntryStore, and s4fs_accept_pages is PageStore and PageRetry.
 */

/*
 * s4fs_dir_version returns the directory's version if it was validated at
 * epoch, or else 0. It is safe under RCU.
 */
static u64 s4fs_dir_version(const struct inode *dir, u64 epoch)
{
	struct s4fs_inode *si = S4FS_I(dir);
	unsigned int seq;
	u64 version;

	do {
		seq = read_seqbegin(&si->lock);
		version = epoch && si->epoch == epoch ? si->version : 0;
	} while (read_seqretry(&si->lock, seq));
	return version;
}

/*
 * s4fs_entry_fresh reports whether what the kernel holds for the entry, or that
 * it holds none, is still what the server serves. It is safe under RCU, where it
 * takes no lock: it then reports an entry it would have to record as not fresh,
 * and the walk asks again with references held.
 */
static bool s4fs_entry_fresh(const struct inode *dir, const struct dentry *dentry,
			     const struct inode *inode, unsigned int flags)
{
	u64 epoch = s4fs_epoch(dir->i_sb);
	u64 under = s4fs_dir_version(dir, epoch);
	struct s4fs_inode *si;
	unsigned int seq;
	bool known, current_epoch;

	if (!under)
		return false;
	if (!inode)
		return (u64)READ_ONCE(dentry->d_fsdata) == under;

	si = S4FS_I(inode);
	do {
		seq = read_seqbegin(&si->lock);
		known = si->version && si->under == under;
		current_epoch = si->epoch >= epoch;
	} while (read_seqretry(&si->lock, seq));
	if (!known || current_epoch)
		return known;
	if (flags & LOOKUP_RCU)
		return false;

	/* Record it for the entries below this one and for getattr. */
	write_seqlock(&si->lock);
	known = si->version && si->under == under;
	if (known && si->epoch < epoch)
		si->epoch = epoch;
	write_sequnlock(&si->lock);
	return known;
}

/* s4fs_saw_dir records the version a reply gives its directory. */
static void s4fs_saw_dir(struct inode *dir, const struct s4fs_call *call)
{
	struct s4fs_inode *si = S4FS_I(dir);
	u64 version = call->resp.parent_version;

	if (!version)
		return;
	write_seqlock(&si->lock);
	if (call->epoch >= si->epoch) {
		if (si->version != version) {
			si->version = version;
			si->under = 0;
			si->attrs = false;
		}
		si->epoch = call->epoch;
	}
	write_sequnlock(&si->lock);
}

/* s4fs_set_attrs stores the attributes of a reply, without the size. */
static void s4fs_set_attrs(struct inode *inode, const struct s4fs_resp_hdr *resp)
{
	struct timespec64 mtime = ns_to_timespec64(resp->mtime_ns);

	WRITE_ONCE(inode->i_mode, (inode->i_mode & ~0777) | (resp->mode & 0777));
	inode_set_mtime_to_ts(inode, mtime);
	inode_set_ctime_to_ts(inode, mtime);
}

/* s4fs_has_unsent_data reports whether the server lacks some cached bytes. */
static bool s4fs_has_unsent_data(struct address_space *mapping)
{
	return mapping_tagged(mapping, PAGECACHE_TAG_DIRTY) ||
	       mapping_tagged(mapping, PAGECACHE_TAG_WRITEBACK);
}

/* s4fs_forget makes the next open or stat of inode ask the server. */
static void s4fs_forget(struct inode *inode)
{
	struct s4fs_inode *si = S4FS_I(inode);

	write_seqlock(&si->lock);
	si->version = 0;
	si->under = 0;
	write_sequnlock(&si->lock);
}

/*
 * s4fs_changed numbers a change of inode the server has answered. A reply to an
 * earlier request may describe the file from before the change. The version no
 * longer names what the kernel holds, so it must not match when someone restores
 * the earlier content.
 */
static void s4fs_changed(struct inode *inode)
{
	struct s4fs_channel *chan = inode->i_sb->s_fs_info;
	struct s4fs_inode *si = S4FS_I(inode);
	s64 now = atomic64_inc_return(&chan->changes);
	s64 old = atomic64_read(&si->changed);

	while (old < now && !atomic64_try_cmpxchg(&si->changed, &old, now))
		;
	s4fs_forget(inode);
}

/*
 * s4fs_newer_here reports whether the file has bytes or a size that the reply to
 * call may lack. The caller holds the inode lock, so no program changes the file
 * meanwhile. Applying such a reply would move the end of the file back, and the
 * next append would overwrite what is there.
 */
static bool s4fs_newer_here(struct inode *inode, const struct s4fs_call *call)
{
	if (s4fs_has_unsent_data(inode->i_mapping))
		return true;

	/* Writeback numbers a change before it clears the folio's tag. */
	smp_rmb();
	return atomic64_read(&S4FS_I(inode)->changed) > call->changes;
}

/*
 * s4fs_refresh applies a reply that describes inode. When the content changed
 * it drops the cached pages. under is the directory version the reply read the
 * entry under, 0 when it read none.
 */
static void s4fs_refresh(struct inode *inode, const struct s4fs_call *call, u64 under)
{
	struct s4fs_channel *chan = inode->i_sb->s_fs_info;
	struct s4fs_inode *si = S4FS_I(inode);
	u64 version = call->resp.version;
	bool regular = S_ISREG(inode->i_mode);
	bool dirty = false, same;

	mutex_lock(&si->refresh);

	/* A reply never replaces a validation made at a later epoch. */
	write_seqlock(&si->lock);
	if (call->epoch < si->epoch) {
		write_sequnlock(&si->lock);
		goto out;
	}
	same = version && version == si->version;
	if (same) {
		if (under)
			si->under = under;
		si->epoch = call->epoch;
		same = si->attrs;
	} else {
		si->version = 0;
		si->under = 0;
		si->mixed = false;
	}
	write_sequnlock(&si->lock);
	if (same)
		goto out;

	/*
	 * Drop the pages of the old content. This waits for page reads in flight,
	 * which hold their folio locks. A page written meanwhile stays, so the
	 * version stays unknown and the next open asks again.
	 */
	if (regular) {
		inode_lock(inode);
		if (READ_ONCE(si->version) != version || !version) {
			if (atomic64_read(&chan->active_extents))
				s4fs_extents_clear(chan, inode->i_ino);
			dirty = invalidate_inode_pages2(inode->i_mapping) ||
				s4fs_newer_here(inode, call);
		}
	}
	if (!dirty) {
		s4fs_set_attrs(inode, &call->resp);
		if (!regular || i_size_read(inode) != call->resp.size)
			i_size_write(inode, call->resp.size);
	}
	/* A change numbered after the check above forgets the version, or is seen here. */
	write_seqlock(&si->lock);
	if (!dirty && !si->mixed && atomic64_read(&si->changed) <= call->changes) {
		si->version = version;
		if (under)
			si->under = under;
		si->epoch = call->epoch;
		si->attrs = true;
	}
	write_sequnlock(&si->lock);
	if (regular)
		inode_unlock(inode);
out:
	mutex_unlock(&si->refresh);
}

/*
 * s4fs_accept_pages reports whether the pages a reply carries may be cached. The
 * caller holds their folio locks and has not marked them up to date.
 *
 * Pages of another version than the kernel holds make the version unknown, so
 * the next open asks again even if the old content returns. When the tree
 * changed since the request, another caller may already hold a newer version,
 * and the read has to ask again.
 */
static bool s4fs_accept_pages(struct inode *inode, const struct s4fs_call *call)
{
	struct s4fs_inode *si = S4FS_I(inode);
	bool accept = true;

	write_seqlock(&si->lock);
	if (!call->resp.version || call->resp.version != si->version) {
		accept = call->epoch == s4fs_epoch(inode->i_sb);
		if (accept) {
			si->version = 0;
			si->under = 0;
			si->mixed = true;
		}
	}
	write_sequnlock(&si->lock);
	return accept;
}

/*
 * s4fs_flush_data sends a file's dirty pages, so the server's next reply covers
 * them. A failure stays recorded for the writer's fsync or close.
 */
static void s4fs_flush_data(struct inode *inode)
{
	if (!S_ISREG(inode->i_mode) || !s4fs_has_unsent_data(inode->i_mapping))
		return;
	filemap_fdatawrite(inode->i_mapping);
	filemap_fdatawait_keep_errors(inode->i_mapping);
}

/* s4fs_read_direct reads folios through a registered disk extent. */
static int s4fs_read_direct(struct inode *inode, const struct kvec *vec, unsigned int nvec,
			    loff_t pos, u32 total)
{
	struct s4fs_channel *chan = inode->i_sb->s_fs_info;
	u32 len = 0, off = 0;
	unsigned int i;
	void *buf;
	int err;

	if (atomic64_read(&chan->active_extents) == 0)
		return -ENOENT;
	buf = kvmalloc(total, GFP_KERNEL);
	if (!buf)
		return -ENOMEM;
	err = s4fs_try_direct_read(chan, inode->i_ino, pos, buf, total, &len);

	/* The server reads a range the extent covers only in part. */
	if (!err && len < total && pos + len < i_size_read(inode))
		err = -ENOENT;
	if (!err) {
		memset(buf + len, 0, total - len);
		for (i = 0; i < nvec; i++) {
			memcpy(vec[i].iov_base, buf + off, vec[i].iov_len);
			off += vec[i].iov_len;
		}
	}
	kvfree(buf);
	return err;
}

/*
 * s4fs_read_folios reads the file's bytes into consecutive locked folios and
 * marks them up to date. It zeroes what lies past the end of the file. The
 * folios stay locked.
 */
static int s4fs_read_folios(struct inode *inode, struct folio **folios, unsigned int nr)
{
	loff_t pos = folio_pos(folios[0]);
	struct kvec vec[S4FS_MAX_BATCH];
	struct s4fs_call call;
	u32 total = 0, off = 0;
	unsigned int i;
	int err;

	for (i = 0; i < nr; i++) {
		vec[i].iov_base = folio_address(folios[i]);
		vec[i].iov_len = folio_size(folios[i]);
		total += vec[i].iov_len;
	}

	err = s4fs_read_direct(inode, vec, nr, pos, total);
	if (err == -ENOENT) {
		do {
			if (fatal_signal_pending(current))
				return -EINTR;
			call = (struct s4fs_call){
				.op = S4FS_OP_READPAGE,
				.inode = inode->i_ino,
				.offset = pos,
				.size = total,
				.vec = vec,
				.nvec = nr,
			};
			err = s4fs_submit(inode->i_sb, &call);
			if (err)
				/* Another writer removed the open file. */
				return err == -ENOENT ? -ESTALE : err;
			if (!(call.resp.flags & S4FS_FLAG_CACHEABLE))
				return -EIO;
		} while (!s4fs_accept_pages(inode, &call));

		for (i = 0; i < nr; i++) {
			u32 have = clamp_t(s64, (s64)call.len - off, 0, vec[i].iov_len);

			memset(vec[i].iov_base + have, 0, vec[i].iov_len - have);
			off += vec[i].iov_len;
		}
	}
	if (err)
		return err;
	for (i = 0; i < nr; i++) {
		flush_dcache_folio(folios[i]);
		folio_mark_uptodate(folios[i]);
	}
	return 0;
}

static int s4fs_read_folio(struct file *file, struct folio *folio)
{
	int err = s4fs_read_folios(folio->mapping->host, &folio, 1);

	folio_unlock(folio);
	return err;
}

static void s4fs_readahead(struct readahead_control *rac)
{
	struct folio *folios[S4FS_MAX_BATCH], *folio;
	unsigned int nr, i;
	u32 total;

	do {
		nr = 0;
		total = 0;
		while (nr < S4FS_MAX_BATCH && total + PAGE_SIZE <= S4FS_MAX_PAGE_DATA &&
		       (folio = readahead_folio(rac))) {
			folios[nr++] = folio;
			total += folio_size(folio);
		}
		if (!nr)
			break;

		/* read_folio repeats a failed read and reports its error. */
		s4fs_read_folios(rac->mapping->host, folios, nr);
		for (i = 0; i < nr; i++)
			folio_unlock(folios[i]);
	} while (nr);
}

/*
 * s4fs_note_reply records what a write or store lost: err, the request's own
 * result, and the server's count of the inode's lost writes from its reply. Any
 * loss is an error for every open file, which its next fsync or close returns.
 * The error and the count change together, so no loss is an error twice. Replies
 * can arrive out of order, so a lower count says nothing. S4FSClose.tla models it.
 */
static void s4fs_note_reply(struct inode *inode, s64 lost, int err)
{
	struct s4fs_inode *si = S4FS_I(inode);

	write_seqlock(&si->lock);
	if (lost > si->lost) {
		si->lost = lost;
		if (!err)
			err = -EIO;
	}
	if (err)
		mapping_set_error(inode->i_mapping, err);
	write_sequnlock(&si->lock);
}

/*
 * s4fs_write_batch sends consecutive folios under writeback and ends it. vec
 * holds the bytes of each folio.
 */
static int s4fs_write_batch(struct address_space *mapping, struct folio **folios,
			    const struct kvec *vec, unsigned int nr)
{
	struct inode *inode = mapping->host;
	struct s4fs_call call = {
		.op = S4FS_OP_WRITEPAGE,
		.inode = inode->i_ino,
		.mtime = inode_get_mtime(inode),
		.vec = vec,
		.nvec = nr,
	};
	unsigned int i;
	int err;

	if (!nr)
		return 0;
	call.offset = folio_pos(folios[0]);
	err = s4fs_submit(inode->i_sb, &call);

	/*
	 * Count the write before a close waiting for the folios looks at it, also
	 * after an error: the server may have accepted a write it did not answer.
	 */
	s4fs_note_reply(inode, call.resp.lost, err);
	atomic64_inc(&S4FS_I(inode)->written);
	s4fs_changed(inode);
	for (i = 0; i < nr; i++)
		folio_end_writeback(folios[i]);
	return err;
}

/* s4fs_send_dirty sends the dirty folios wbc asks for. The caller holds cut. */
static int s4fs_send_dirty(struct address_space *mapping, struct writeback_control *wbc)
{
	struct folio *batch[S4FS_MAX_BATCH], *folio = NULL;
	struct kvec vec[S4FS_MAX_BATCH];
	unsigned int nr = 0;
	loff_t isize, end = 0;
	int err = 0, send_err;

	while ((folio = writeback_iter(mapping, wbc, folio, &err))) {
		/* Send the batch before a folio that does not continue it. */
		if (nr && (nr == S4FS_MAX_BATCH || folio_pos(folio) != end ||
			   end + folio_size(folio) - folio_pos(batch[0]) > S4FS_MAX_PAGE_DATA)) {
			send_err = s4fs_write_batch(mapping, batch, vec, nr);
			if (send_err && !err)
				err = send_err;
			nr = 0;
		}

		/*
		 * Read the size again for each folio. A write extends the file
		 * while it holds the lock of the folio it dirties, so a size read
		 * before this lock can miss bytes whose dirty bit is now clear.
		 */
		isize = i_size_read(mapping->host);
		if (folio_pos(folio) >= isize) {
			/* A truncate cut the folio off. */
			folio_unlock(folio);
			continue;
		}
		vec[nr].iov_base = folio_address(folio);
		vec[nr].iov_len = min_t(loff_t, isize - folio_pos(folio), folio_size(folio));
		end = folio_pos(folio) + vec[nr].iov_len;
		folio_start_writeback(folio);
		folio_unlock(folio);
		batch[nr++] = folio;
	}
	send_err = s4fs_write_batch(mapping, batch, vec, nr);
	return err ? err : send_err;
}

static int s4fs_writepages(struct address_space *mapping, struct writeback_control *wbc)
{
	struct s4fs_channel *chan = mapping->host->i_sb->s_fs_info;
	struct s4fs_inode *si = S4FS_I(mapping->host);
	int err;

	/*
	 * A truncate holds cut until the server answers it, so a killed server must
	 * not wait here. Its pages stay dirty.
	 */
	if (current->files != chan->owner)
		down_read(&si->cut);
	else if (down_read_killable(&si->cut))
		return -EINTR;
	err = s4fs_send_dirty(mapping, wbc);
	up_read(&si->cut);
	return err;
}

/* s4fs_simple_call sends an operation that needs no reply data. */
static int s4fs_simple_call(struct super_block *sb, u64 ino, u32 op)
{
	struct s4fs_call call = { .op = op, .inode = ino };

	return s4fs_submit(sb, &call);
}

/*
 * s4fs_store sends op, which stores the writes the server accepted for inode.
 * Callers may overlap: each sends its own request, so none returns before the
 * writes it waited for are stored. A failure is an error for every open file.
 */
static int s4fs_store(struct inode *inode, u32 op)
{
	struct s4fs_inode *si = S4FS_I(inode);
	struct s4fs_call call = { .op = op, .inode = inode->i_ino };
	u64 written = atomic64_read(&si->written);
	int err = s4fs_submit(inode->i_sb, &call);

	s4fs_note_reply(inode, call.resp.lost, err == -EINTR ? 0 : err);
	if (!err)
		WRITE_ONCE(si->stored, written);
	return err;
}

static int s4fs_fsync(struct file *file, loff_t start, loff_t end, int datasync)
{
	int err = file_write_and_wait_range(file, start, end);
	int store_err;

	if (err)
		return err;
	store_err = s4fs_store(file_inode(file), S4FS_OP_FSYNC);
	err = file_check_and_advance_wb_err(file);
	return err ? err : store_err;
}

/*
 * s4fs_write_begin returns the locked folio a buffered write copies into. A
 * write that covers only part of the folio reads the file's bytes around it
 * first, because writeback sends the whole folio.
 */
static int s4fs_write_begin(const struct kiocb *iocb, struct address_space *mapping,
			    loff_t pos, unsigned int len, struct folio **foliop,
			    void **fsdata)
{
	struct inode *inode = mapping->host;
	struct folio *folio;
	int err;

	folio = __filemap_get_folio(mapping, pos >> PAGE_SHIFT, FGP_WRITEBEGIN,
				    mapping_gfp_mask(mapping));
	if (IS_ERR(folio))
		return PTR_ERR(folio);

	if (!folio_test_uptodate(folio) && len < folio_size(folio)) {
		if (folio_pos(folio) >= i_size_read(inode)) {
			folio_zero_range(folio, 0, folio_size(folio));
			folio_mark_uptodate(folio);
		} else {
			err = s4fs_read_folios(inode, &folio, 1);
			if (err) {
				folio_unlock(folio);
				folio_put(folio);
				return err;
			}
		}
	}
	*foliop = folio;
	return 0;
}

static int s4fs_write_end(const struct kiocb *iocb, struct address_space *mapping,
			  loff_t pos, unsigned int len, unsigned int copied,
			  struct folio *folio, void *fsdata)
{
	struct inode *inode = mapping->host;
	loff_t last_pos = pos + copied;

	if (!folio_test_uptodate(folio)) {
		/*
		 * The write covers this folio, so write_begin read nothing. A
		 * short copy leaves bytes nobody wrote: have the caller retry.
		 */
		if (copied < len) {
			folio_unlock(folio);
			folio_put(folio);
			return 0;
		}
		folio_mark_uptodate(folio);
	}
	if (last_pos > inode->i_size)
		i_size_write(inode, last_pos);
	folio_mark_dirty(folio);
	folio_unlock(folio);
	folio_put(folio);
	return copied;
}

static const struct address_space_operations s4fs_aops = {
	.read_folio  = s4fs_read_folio,
	.readahead   = s4fs_readahead,
	.writepages  = s4fs_writepages,
	.write_begin = s4fs_write_begin,
	.write_end   = s4fs_write_end,
	.dirty_folio = filemap_dirty_folio,
	.migrate_folio = filemap_migrate_folio,
};

/* s4fs_touch gives inode the current time after a local change. */
static void s4fs_touch(struct inode *inode)
{
	inode_set_mtime_to_ts(inode, inode_set_ctime_current(inode));
}

static int s4fs_setattr(struct mnt_idmap *idmap, struct dentry *dentry, struct iattr *attr)
{
	struct inode *inode = d_inode(dentry);
	struct s4fs_inode *si = S4FS_I(inode);
	struct s4fs_call call = { .inode = inode->i_ino };
	int err;

	err = setattr_prepare(idmap, dentry, attr);
	if (err)
		return err;

	if (attr->ia_valid & ATTR_SIZE) {
		/*
		 * Cut the stored file first, so a truncate the server refuses keeps
		 * the cached bytes and size. Send no page until the cached file is
		 * cut too: one past the new end would extend the stored file again.
		 */
		if (down_write_killable(&si->cut))
			return -EINTR;
		call.op = S4FS_OP_TRUNCATE;
		call.offset = attr->ia_size;
		if (attr->ia_valid & ATTR_MTIME)
			call.mtime = attr->ia_mtime;
		err = s4fs_submit(inode->i_sb, &call);
		s4fs_changed(inode);
		if (!err)
			truncate_setsize(inode, attr->ia_size);
		up_write(&si->cut);
		if (err)
			return err;
	} else if (attr->ia_valid & ATTR_MTIME) {
		/* A later write of the data would store its own time. */
		s4fs_flush_data(inode);
		call.size |= S4FS_SETATTR_MTIME;
		call.mtime = attr->ia_mtime;
	}
	if (attr->ia_valid & ATTR_MODE) {
		call.size |= S4FS_SETATTR_MODE;
		call.mode = attr->ia_mode & 07777;
	}
	if (call.size) {
		call.op = S4FS_OP_SETATTR;
		call.offset = 0;
		err = s4fs_submit(inode->i_sb, &call);
		s4fs_changed(inode);
		if (err)
			return err;
	}
	setattr_copy(idmap, inode, attr);
	return 0;
}

static int s4fs_getattr(struct mnt_idmap *idmap, const struct path *path, struct kstat *stat,
			u32 request_mask, unsigned int flags)
{
	struct inode *inode = d_inode(path->dentry);
	struct s4fs_inode *si = S4FS_I(inode);

	/*
	 * Ask the server unless the attributes are current. A file open for
	 * writing here has its size and time here.
	 */
	if (!(flags & AT_STATX_DONT_SYNC) &&
	    !(s4fs_dir_version(inode, s4fs_epoch(inode->i_sb)) && READ_ONCE(si->attrs)) &&
	    !(S_ISREG(inode->i_mode) && inode_is_open_for_write(inode))) {
		struct s4fs_call call = { .op = S4FS_OP_GETATTR, .inode = inode->i_ino };
		int err;

		s4fs_flush_data(inode);
		err = s4fs_submit(inode->i_sb, &call);
		if (err && err != -ENOENT)
			return err;

		/* An open file removed outside the mount keeps its last attributes. */
		if (!err)
			s4fs_refresh(inode, &call, 0);
	}
	generic_fillattr(idmap, request_mask, inode, stat);
	stat->blocks = DIV_ROUND_UP_ULL(stat->size, SECTOR_SIZE);
	return 0;
}

static const char *s4fs_get_link(struct dentry *dentry, struct inode *inode,
				 struct delayed_call *done)
{
	struct s4fs_call call = { .op = S4FS_OP_READLINK, .inode = inode->i_ino, .nvec = 1 };
	struct kvec vec = { .iov_len = PATH_MAX - 1 };
	char *link;
	int err;

	if (!dentry)
		return ERR_PTR(-ECHILD);
	link = kmalloc(PATH_MAX, GFP_KERNEL);
	if (!link)
		return ERR_PTR(-ENOMEM);
	vec.iov_base = link;
	call.vec = &vec;
	err = s4fs_submit(inode->i_sb, &call);
	if (err) {
		kfree(link);
		return ERR_PTR(err);
	}
	link[call.len] = '\0';
	set_delayed_call(done, kfree_link, link);
	return link;
}

static const struct inode_operations s4fs_symlink_iops = {
	.get_link = s4fs_get_link,
	.setattr  = s4fs_setattr,
	.getattr  = s4fs_getattr,
};

static const struct inode_operations s4fs_file_iops = {
	.setattr = s4fs_setattr,
	.getattr = s4fs_getattr,
};

/*
 * s4fs_file_flush stores a file's writes when a program closes it, so they are
 * older than an outside edit made after the close. S4FSClose.tla models it. It
 * returns an error once for each open file that may have lost a write. A removed
 * file has nothing to store.
 */
static int s4fs_file_flush(struct file *file, fl_owner_t id)
{
	struct inode *inode = file_inode(file);
	struct s4fs_inode *si = S4FS_I(inode);
	int err, store_err = 0;

	if (!(file->f_mode & FMODE_WRITE) || !inode->i_nlink)
		return 0;
	filemap_fdatawrite(file->f_mapping);
	filemap_fdatawait_keep_errors(file->f_mapping);
	if (atomic64_read(&si->written) != READ_ONCE(si->stored))
		store_err = s4fs_store(inode, S4FS_OP_FLUSH);
	err = file_check_and_advance_wb_err(file);
	return err ? err : store_err;
}

/*
 * s4fs_file_release stores what was written after the last close: through a
 * mapping, which keeps the file until it is unmapped, or by a write another
 * thread was still in. Nobody is left to take an error.
 */
static int s4fs_file_release(struct inode *inode, struct file *file)
{
	s4fs_file_flush(file, NULL);
	return 0;
}

static const struct file_operations s4fs_file_ops = {
	.llseek      = generic_file_llseek,
	.read_iter   = generic_file_read_iter,
	.write_iter  = generic_file_write_iter,
	.mmap        = generic_file_mmap,
	.flush       = s4fs_file_flush,
	.release     = s4fs_file_release,
	.fsync       = s4fs_fsync,
	.splice_read = filemap_splice_read,
};

static const struct inode_operations s4fs_dir_iops;
static const struct file_operations s4fs_dir_fops;

static bool s4fs_inode_is_new(struct inode *inode)
{
#if LINUX_VERSION_CODE >= KERNEL_VERSION(6, 19, 0)
	return inode_state_read_once(inode) & I_NEW;
#else
	return READ_ONCE(inode->i_state) & I_NEW;
#endif
}

/* s4fs_init_inode sets up a new locked inode of mode and unlocks it. */
static void s4fs_init_inode(struct inode *inode, umode_t mode)
{
	inode_init_owner(&nop_mnt_idmap, inode, NULL, mode);
	inode->i_mapping->a_ops = &s4fs_aops;
	if (S_ISDIR(mode)) {
		inode->i_op = &s4fs_dir_iops;
		inode->i_fop = &s4fs_dir_fops;
		/* One link means that the count of subdirectories is unknown. */
		set_nlink(inode, 1);
	} else if (S_ISLNK(mode)) {
		inode->i_op = &s4fs_symlink_iops;
	} else {
		inode->i_op = &s4fs_file_iops;
		inode->i_fop = &s4fs_file_ops;
	}
}

/*
 * s4fs_iget returns the inode a lookup or create reply describes. The server
 * keeps an entry's number while it keeps its type, so the cached pages of an
 * entry looked up again survive if its content did not change.
 */
static struct inode *s4fs_iget(struct inode *dir, const struct s4fs_call *call)
{
	const struct s4fs_resp_hdr *resp = &call->resp;
	struct s4fs_inode *si;
	struct inode *inode;

	inode = iget_locked(dir->i_sb, resp->inode);
	if (!inode)
		return ERR_PTR(-ENOMEM);
	if (!s4fs_inode_is_new(inode)) {
		if ((inode->i_mode ^ resp->mode) & S_IFMT) {
			iput(inode);
			return ERR_PTR(-ESTALE);
		}
		s4fs_refresh(inode, call, resp->parent_version);
		return inode;
	}

	s4fs_init_inode(inode, resp->mode);
	s4fs_set_attrs(inode, resp);
	inode_set_atime_to_ts(inode, inode_get_mtime(inode));
	i_size_write(inode, resp->size);
	si = S4FS_I(inode);
	si->version = resp->version;
	si->under = resp->parent_version;
	si->epoch = call->epoch;
	si->attrs = true;
	si->lost = resp->lost;
	unlock_new_inode(inode);
	return inode;
}

static struct dentry *s4fs_lookup(struct inode *dir, struct dentry *dentry, unsigned int flags)
{
	struct s4fs_call call = {
		.op = S4FS_OP_LOOKUP,
		.inode = dir->i_ino,
		.name = &dentry->d_name,
	};
	struct inode *inode = NULL;
	int err;

	err = s4fs_submit(dir->i_sb, &call);
	if (err && err != -ENOENT)
		return ERR_PTR(err);
	s4fs_saw_dir(dir, &call);
	if (err)
		WRITE_ONCE(dentry->d_fsdata, (void *)call.resp.parent_version);
	else
		inode = s4fs_iget(dir, &call);
	return d_splice_alias(inode, dentry);
}

/*
 * s4fs_d_revalidate checks a cached entry against the directory it is looked up
 * in. Path walks have just checked that directory, except the first one.
 */
static int s4fs_d_revalidate(struct inode *dir, const struct qstr *name, struct dentry *dentry,
			     unsigned int flags)
{
	struct inode *inode = d_inode_rcu(dentry);
	struct s4fs_call call = {
		.op = S4FS_OP_LOOKUP,
		.inode = dir->i_ino,
		.name = name,
	};
	int err;

	if (s4fs_entry_fresh(dir, dentry, inode, flags))
		return 1;
	if (flags & LOOKUP_RCU)
		return -ECHILD;

	if (inode)
		s4fs_flush_data(inode);
	err = s4fs_submit(dir->i_sb, &call);
	if (err && err != -ENOENT)
		return err;
	s4fs_saw_dir(dir, &call);
	if (err) {
		if (inode)
			return 0;
		WRITE_ONCE(dentry->d_fsdata, (void *)call.resp.parent_version);
		return 1;
	}

	/* Another entry took the name. */
	if (!inode || inode->i_ino != call.resp.inode)
		return 0;
	s4fs_refresh(inode, &call, call.resp.parent_version);
	return 1;
}

static const struct dentry_operations s4fs_dops = {
	.d_revalidate = s4fs_d_revalidate,
};

/*
 * s4fs_make sends call, which creates dentry in dir, and gives the dentry its
 * inode.
 */
static int s4fs_make(struct inode *dir, struct dentry *dentry, struct s4fs_call *call)
{
	struct inode *inode;
	int err;

	call->inode = dir->i_ino;
	call->name = &dentry->d_name;
	call->mtime = current_time(dir);
	err = s4fs_submit(dir->i_sb, call);
	if (err)
		return err;
	s4fs_touch(dir);
	s4fs_saw_dir(dir, call);
	inode = s4fs_iget(dir, call);
	if (IS_ERR(inode)) {
		d_drop(dentry);
		return PTR_ERR(inode);
	}
	d_instantiate(dentry, inode);
	return 0;
}

#if LINUX_VERSION_CODE >= KERNEL_VERSION(7, 0, 0)
static int s4fs_create(struct mnt_idmap *idmap, struct inode *dir,
		       struct dentry *dentry, umode_t mode)
#else
static int s4fs_create(struct mnt_idmap *idmap, struct inode *dir,
		       struct dentry *dentry, umode_t mode, bool excl)
#endif
{
	struct s4fs_call call = { .op = S4FS_OP_CREATE, .mode = mode & 07777 };

	return s4fs_make(dir, dentry, &call);
}

static struct dentry *s4fs_mkdir(struct mnt_idmap *idmap, struct inode *dir,
				 struct dentry *dentry, umode_t mode)
{
	struct s4fs_call call = { .op = S4FS_OP_MKDIR, .mode = mode & 07777 };

	return ERR_PTR(s4fs_make(dir, dentry, &call));
}

static int s4fs_symlink(struct mnt_idmap *idmap, struct inode *dir,
			struct dentry *dentry, const char *target)
{
	struct kvec vec = { .iov_base = (void *)target, .iov_len = strlen(target) };
	struct s4fs_call call = { .op = S4FS_OP_SYMLINK, .vec = &vec, .nvec = 1 };

	return s4fs_make(dir, dentry, &call);
}

static int s4fs_unlink(struct inode *dir, struct dentry *dentry)
{
	struct s4fs_call call = {
		.op = S4FS_OP_UNLINK,
		.inode = dir->i_ino,
		.name = &dentry->d_name,
		.mtime = current_time(dir),
	};
	int err;

	/* The server refuses a directory that has entries. */
	err = s4fs_submit(dir->i_sb, &call);
	if (err)
		return err;
	s4fs_touch(dir);
	clear_nlink(d_inode(dentry));
	return 0;
}

static int s4fs_rename(struct mnt_idmap *idmap, struct inode *old_dir,
		       struct dentry *old_dentry, struct inode *new_dir,
		       struct dentry *new_dentry, unsigned int flags)
{
	struct kvec vec = {
		.iov_base = (void *)new_dentry->d_name.name,
		.iov_len = new_dentry->d_name.len,
	};
	struct s4fs_call call = {
		.op = S4FS_OP_RENAME,
		.inode = old_dir->i_ino,
		.offset = new_dir->i_ino,
		.name = &old_dentry->d_name,
		.mtime = current_time(old_dir),
		.vec = &vec,
		.nvec = 1,
	};
	int err;

	/* The caller checked that the new name is free for RENAME_NOREPLACE. */
	if (flags & ~RENAME_NOREPLACE)
		return -EINVAL;
	if (new_dentry->d_name.len >= S4FS_MAX_NAME)
		return -ENAMETOOLONG;
	err = s4fs_submit(old_dir->i_sb, &call);
	if (err)
		return err;
	if (d_really_is_positive(new_dentry))
		clear_nlink(d_inode(new_dentry));
	s4fs_forget(d_inode(old_dentry));
	s4fs_touch(old_dir);
	s4fs_touch(new_dir);
	return 0;
}

/* s4fs_listing is one READDIR reply an open directory keeps. */
struct s4fs_listing {
	struct s4fs_listing *next;
	u32 len;
	u8 data[] __counted_by(len);
};

/*
 * s4fs_open_dir is the listing an open directory reads, from its first read
 * until it is rewound or closed. Reading a kept listing by position skips and
 * repeats nothing while the caller removes the entries it was given.
 */
struct s4fs_open_dir {
	struct s4fs_listing *first;
	/* The record at position pos: chunk and offset. */
	struct s4fs_listing *at;
	u32 off;
	loff_t pos;
};

/* The position of the first entry after "." and "..". */
#define S4FS_FIRST_POS 2

static void s4fs_free_listing(struct s4fs_listing *l)
{
	while (l) {
		struct s4fs_listing *next = l->next;

		kvfree(l);
		l = next;
	}
}

/*
 * s4fs_record_len returns the length of the record at off, 0 at the end of the
 * listing or for a record cut off.
 */
static u32 s4fs_record_len(const u8 *data, u32 len, u32 off)
{
	if (off + 2 > len || off + 2 + data[off + 1] > len)
		return 0;
	return 2 + data[off + 1];
}

/*
 * s4fs_list reads all entries of a directory in name order. Each request
 * continues after the last name of the one before, so changes between requests
 * neither repeat nor drop an entry that stays.
 */
static struct s4fs_listing *s4fs_list(struct inode *dir)
{
	struct s4fs_listing *first, **last, *l;
	struct kvec vec = { .iov_len = S4FS_MAX_PAGE_DATA };
	struct s4fs_call call;
	struct qstr after = {};
	u32 off, at, n;
	int err = 0;

	vec.iov_base = kvmalloc(vec.iov_len, GFP_KERNEL);
	if (!vec.iov_base)
		return ERR_PTR(-ENOMEM);
	first = NULL;
	last = &first;
	do {
		if (fatal_signal_pending(current)) {
			err = -EINTR;
			break;
		}
		call = (struct s4fs_call){
			.op = S4FS_OP_READDIR,
			.inode = dir->i_ino,
			.name = &after,
			.vec = &vec,
			.nvec = 1,
		};
		err = s4fs_submit(dir->i_sb, &call);
		if (err)
			break;
		at = 0;
		for (off = 0; (n = s4fs_record_len(vec.iov_base, call.len, off)); off += n)
			at = off;
		l = kvmalloc(struct_size(l, data, off), GFP_KERNEL);
		if (!l) {
			err = -ENOMEM;
			break;
		}
		l->next = NULL;
		l->len = off;
		memcpy(l->data, vec.iov_base, off);
		*last = l;
		last = &l->next;
		if (off)
			after = (struct qstr)QSTR_INIT(l->data + at + 2, l->data[at + 1]);
	} while (off && (call.resp.flags & S4FS_FLAG_MORE));
	kvfree(vec.iov_base);
	if (err) {
		s4fs_free_listing(first);
		return ERR_PTR(err);
	}
	return first;
}

static int s4fs_open_directory(struct inode *inode, struct file *file)
{
	file->private_data = kzalloc(sizeof(struct s4fs_open_dir), GFP_KERNEL);
	return file->private_data ? 0 : -ENOMEM;
}

static int s4fs_release_directory(struct inode *inode, struct file *file)
{
	struct s4fs_open_dir *od = file->private_data;

	s4fs_free_listing(od->first);
	kfree(od);
	return 0;
}

static int s4fs_readdir(struct file *file, struct dir_context *ctx)
{
	struct s4fs_open_dir *od = file->private_data;
	u32 n;

	/* Read the directory again after a rewind. */
	if (ctx->pos < S4FS_FIRST_POS) {
		s4fs_free_listing(od->first);
		od->first = NULL;
	}
	if (!dir_emit_dots(file, ctx))
		return 0;
	if (!od->first) {
		struct s4fs_listing *first = s4fs_list(file_inode(file));

		if (IS_ERR(first))
			return PTR_ERR(first);
		od->first = first;
		od->pos = LLONG_MAX;
	}

	/* Start over for a position before the last one read. */
	if (ctx->pos < od->pos) {
		od->at = od->first;
		od->off = 0;
		od->pos = S4FS_FIRST_POS;
	}
	while (od->at) {
		const u8 *rec = od->at->data + od->off;

		n = s4fs_record_len(od->at->data, od->at->len, od->off);
		if (!n) {
			od->at = od->at->next;
			od->off = 0;
			continue;
		}

		if (od->pos >= ctx->pos) {
			if (!dir_emit(ctx, (const char *)rec + 2, rec[1],
				      S4FS_ROOT_INO + od->pos, rec[0]))
				return 0;
			ctx->pos = od->pos + 1;
		}
		od->off += n;
		od->pos++;
	}
	return 0;
}

static const struct inode_operations s4fs_dir_iops = {
	.lookup  = s4fs_lookup,
	.create  = s4fs_create,
	.mkdir   = s4fs_mkdir,
	.symlink = s4fs_symlink,
	.unlink  = s4fs_unlink,
	.rmdir   = s4fs_unlink,
	.rename  = s4fs_rename,
	.setattr = s4fs_setattr,
	.getattr = s4fs_getattr,
};

static const struct file_operations s4fs_dir_fops = {
	.open           = s4fs_open_directory,
	.release        = s4fs_release_directory,
	.llseek         = generic_file_llseek,
	.read           = generic_read_dir,
	.iterate_shared = s4fs_readdir,
	.fsync          = s4fs_fsync,
};

static int s4fs_sync_fs(struct super_block *sb, int wait)
{
	if (!wait || sb_rdonly(sb))
		return 0;
	/* An unmount has already dropped the root dentry. */
	return s4fs_simple_call(sb, S4FS_ROOT_INO, S4FS_OP_FSYNC);
}

static struct kmem_cache *s4fs_inode_cache;

static void s4fs_init_once(void *obj)
{
	struct s4fs_inode *si = obj;

	mutex_init(&si->refresh);
	init_rwsem(&si->cut);
	seqlock_init(&si->lock);
	inode_init_once(&si->vfs_inode);
}

static struct inode *s4fs_alloc_inode(struct super_block *sb)
{
	struct s4fs_inode *si = alloc_inode_sb(sb, s4fs_inode_cache, GFP_KERNEL);

	if (!si)
		return NULL;
	si->version = 0;
	si->under = 0;
	si->epoch = 0;
	si->attrs = false;
	si->mixed = false;
	atomic64_set(&si->written, 0);
	si->stored = 0;
	si->lost = 0;
	atomic64_set(&si->changed, 0);
	return &si->vfs_inode;
}

/* s4fs_free_inode runs after an RCU grace period. */
static void s4fs_free_inode(struct inode *inode)
{
	kmem_cache_free(s4fs_inode_cache, S4FS_I(inode));
}

static const struct super_operations s4fs_sops = {
	.alloc_inode = s4fs_alloc_inode,
	.free_inode  = s4fs_free_inode,
	.statfs      = simple_statfs,
	.sync_fs     = s4fs_sync_fs,
};

static int s4fs_parse_param(struct fs_context *fc, struct fs_parameter *param)
{
	struct s4fs_fs_ctx *ctx = fc->fs_private;
	struct fs_parse_result result;
	int opt;

	opt = fs_parse(fc, s4fs_fs_parameters, param, &result);
	if (opt < 0)
		return opt;

	switch (opt) {
	case Opt_fd:
		ctx->fd = result.uint_32;
		return 0;
	default:
		return -EINVAL;
	}
}

static int s4fs_fill_super(struct super_block *sb, struct fs_context *fc)
{
	struct s4fs_fs_ctx *ctx = fc->fs_private;
	struct file *dev_file;
	struct s4fs_channel *chan;
	struct inode *root;

	if (!ctx || ctx->fd < 0)
		return -EINVAL;

	dev_file = fget(ctx->fd);
	if (!dev_file)
		return -EBADF;
	if (dev_file->f_op != &s4fs_dev_fops || !dev_file->private_data) {
		fput(dev_file);
		return -EINVAL;
	}
	chan = dev_file->private_data;
	s4fs_chan_get(chan);
	fput(dev_file);

	sb->s_fs_info = chan;
	sb->s_magic = S4FS_MAGIC;
	sb->s_op = &s4fs_sops;
	sb->s_maxbytes = MAX_LFS_FILESIZE;
	sb->s_blocksize = PAGE_SIZE;
	sb->s_blocksize_bits = PAGE_SHIFT;
	sb->s_time_gran = 1;
	sb->s_flags |= SB_NOATIME;
	set_default_d_op(sb, &s4fs_dops);

	if (super_setup_bdi(sb)) {
		sb->s_fs_info = NULL;
		s4fs_chan_put(chan);
		return -ENOMEM;
	}

	/* The server may start after the mount, so the first use reads the root. */
	root = iget_locked(sb, S4FS_ROOT_INO);
	if (!root) {
		sb->s_fs_info = NULL;
		s4fs_chan_put(chan);
		return -ENOMEM;
	}
	s4fs_init_inode(root, S_IFDIR | 0755);
	unlock_new_inode(root);

	sb->s_root = d_make_root(root);
	if (!sb->s_root) {
		sb->s_fs_info = NULL;
		s4fs_chan_put(chan);
		return -ENOMEM;
	}
	return 0;
}

static int s4fs_get_tree(struct fs_context *fc)
{
	return get_tree_nodev(fc, s4fs_fill_super);
}

static void s4fs_free_fc(struct fs_context *fc)
{
	kfree(fc->fs_private);
}

static const struct fs_context_operations s4fs_context_ops = {
	.parse_param = s4fs_parse_param,
	.get_tree    = s4fs_get_tree,
	.free        = s4fs_free_fc,
};

static int s4fs_init_fs_context(struct fs_context *fc)
{
	struct s4fs_fs_ctx *ctx = kzalloc(sizeof(*ctx), GFP_KERNEL);

	if (!ctx)
		return -ENOMEM;
	ctx->fd = -1;
	fc->fs_private = ctx;
	fc->ops = &s4fs_context_ops;
	return 0;
}

static void s4fs_kill_sb(struct super_block *sb)
{
	struct s4fs_channel *chan = sb->s_fs_info;

	kill_anon_super(sb);
	if (chan) {
		/* Path walks under RCU read the epoch in the ring. */
		synchronize_rcu();
		s4fs_chan_put(chan);
	}
}

static struct file_system_type s4fs_fs_type = {
	.owner           = THIS_MODULE,
	.name            = "s4fs",
	.init_fs_context = s4fs_init_fs_context,
	.parameters      = s4fs_fs_parameters,
	.kill_sb         = s4fs_kill_sb,
};

static int __init s4fs_init(void)
{
	int err;

	s4fs_inode_cache = kmem_cache_create("s4fs_inode", sizeof(struct s4fs_inode), 0,
					     SLAB_RECLAIM_ACCOUNT | SLAB_ACCOUNT, s4fs_init_once);
	if (!s4fs_inode_cache)
		return -ENOMEM;
	err = misc_register(&s4fs_misc);
	if (err)
		goto out_cache;
	err = register_filesystem(&s4fs_fs_type);
	if (err)
		goto out_misc;
	return 0;

out_misc:
	misc_deregister(&s4fs_misc);
out_cache:
	kmem_cache_destroy(s4fs_inode_cache);
	return err;
}

static void __exit s4fs_exit(void)
{
	unregister_filesystem(&s4fs_fs_type);
	misc_deregister(&s4fs_misc);
	/* Wait for the inodes RCU still has to free. */
	rcu_barrier();
	kmem_cache_destroy(s4fs_inode_cache);
}

module_init(s4fs_init);
module_exit(s4fs_exit);

MODULE_LICENSE("GPL");
MODULE_AUTHOR("Aperture Robotics");
MODULE_DESCRIPTION("Spacewave OS high-performance multi-mount read/write page-cache UnixFS kernel filesystem");
