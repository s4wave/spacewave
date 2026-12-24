// SPDX-License-Identifier: GPL-2.0
/*
 * s4fs.c - High-performance multi-mount read/write page-cache-backed Linux
 * kernel filesystem for Spacewave OS.
 *
 * Implements the kernel side of db/unixfs/s4fs/S4FSProtocol.tla:
 *   - Per-mount /dev/s4fs channel passed via mount option "-o fd=<N>", so /
 *     (read-only), /data (read/write), and any number of containers run
 *     concurrently with independent queues and zero shared global lock.
 *   - Concurrent multi-request queue per mount with epoll (.poll) support.
 *   - Disconnect draining: closing /dev/s4fs immediately wakes every pending
 *     kernel waiter (read, writeback, or fsync) with -EIO.
 *   - Full VFS directory, file, and symlink ops (lookup, readdir, create,
 *     mkdir, unlink, rmdir, rename, readlink, setattr/truncate, read_folio,
 *     write_begin/write_end, writepages, fsync).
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
#include <linux/pagemap.h>
#include <linux/poll.h>
#include <linux/refcount.h>
#include <linux/slab.h>
#include <linux/spinlock.h>
#include <linux/uaccess.h>
#include <linux/version.h>
#include <linux/vmalloc.h>
#include <linux/wait.h>
#include <linux/writeback.h>

#include "s4fs_proto.h"

#define S4FS_MAGIC 0x53344653 /* "S4FS" */

struct s4fs_pending {
	struct list_head list;
	struct s4fs_req req;
	struct s4fs_resp resp;
	struct completion done;
	bool completed;
	/* resubmit tells the waiter to send its request through the ring. */
	bool resubmit;
};

struct s4fs_extent_entry {
	struct list_head list;
	struct s4fs_extent_arg arg;
};

struct s4fs_channel {
	refcount_t refcnt;
	spinlock_t lock;
	spinlock_t ext_lock;
	struct mutex sq_mutex;
	bool ready;
	bool ring_enabled;
	fl_owner_t owner;
	u64 gen;
	u64 next_id;
	struct s4fs_ring *ring;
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
	struct list_head queued;
	struct list_head inflight;
	wait_queue_head_t poll_wq;
	wait_queue_head_t ring_wq;
};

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

static size_t s4fs_req_copy_bytes(const struct s4fs_req *req)
{
	size_t hdr = offsetof(struct s4fs_req, data);

	if ((req->op == S4FS_OP_WRITEPAGE || req->op == S4FS_OP_RENAME) &&
	    req->size > 0) {
		u32 n = req->size > S4FS_MAX_PAGE_DATA ? S4FS_MAX_PAGE_DATA : req->size;
		return hdr + n;
	}
	return hdr;
}

static size_t s4fs_resp_copy_bytes(const struct s4fs_resp *resp)
{
	size_t hdr = offsetof(struct s4fs_resp, data);
	u32 n = resp->data_len > S4FS_MAX_PAGE_DATA ? S4FS_MAX_PAGE_DATA : resp->data_len;

	return hdr + n;
}

static void s4fs_chan_drain(struct s4fs_channel *chan)
{
	struct s4fs_pending *p, *tmp;
	unsigned long flags;

	spin_lock_irqsave(&chan->lock, flags);
	chan->ready = false;
	if (chan->ring)
		WRITE_ONCE(chan->ring->hdr.flags,
			   READ_ONCE(chan->ring->hdr.flags) | S4FS_RING_FLAG_CLOSED);
	list_for_each_entry_safe(p, tmp, &chan->queued, list) {
		list_del_init(&p->list);
		p->resp.err = EIO;
		p->resp.flags = 0;
		p->completed = true;
		complete(&p->done);
	}
	list_for_each_entry_safe(p, tmp, &chan->inflight, list) {
		list_del_init(&p->list);
		p->resp.err = EIO;
		p->resp.flags = 0;
		p->completed = true;
		complete(&p->done);
	}
	spin_unlock_irqrestore(&chan->lock, flags);
	s4fs_extents_clear(chan, 0);
	wake_up_interruptible_all(&chan->poll_wq);
	wake_up_interruptible_all(&chan->ring_wq);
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

static int s4fs_submit_ring(struct s4fs_channel *chan, const struct s4fs_req *in,
			    struct s4fs_resp *out)
{
	struct s4fs_pending *p;
	struct s4fs_ring *ring;
	unsigned long flags;
	u32 tail;
	int err;

	p = kvzalloc(sizeof(*p), GFP_KERNEL);
	if (!p)
		return -ENOMEM;

	init_completion(&p->done);

	if (mutex_lock_killable(&chan->sq_mutex)) {
		kvfree(p);
		return -EINTR;
	}

	/* RING_SETUP publishes the ring under sq_mutex. */
	ring = chan->ring;

	/* Wait for a free SQ slot (bounded ring backpressure per S4FSProtocol.tla). */
	err = wait_event_killable(chan->ring_wq, ({
		bool ok;
		u32 head = smp_load_acquire(&ring->hdr.sq_head);
		u32 cur_tail = READ_ONCE(ring->hdr.sq_tail);

		spin_lock_irqsave(&chan->lock, flags);
		ok = !chan->ready || (u32)(cur_tail - head) < S4FS_RING_SLOTS;
		spin_unlock_irqrestore(&chan->lock, flags);
		ok;
	}));
	if (err) {
		mutex_unlock(&chan->sq_mutex);
		kvfree(p);
		return err;
	}

	spin_lock_irqsave(&chan->lock, flags);
	if (!chan->ready) {
		spin_unlock_irqrestore(&chan->lock, flags);
		mutex_unlock(&chan->sq_mutex);
		kvfree(p);
		return -EIO;
	}
	p->req.id = ++chan->next_id;
	p->req.gen = chan->gen;
	list_add_tail(&p->list, &chan->inflight);
	spin_unlock_irqrestore(&chan->lock, flags);

	tail = READ_ONCE(ring->hdr.sq_tail);
	{
		struct s4fs_req *slot = &ring->sq[tail & S4FS_RING_MASK];

		memcpy(slot, in, s4fs_req_copy_bytes(in));
		slot->id = p->req.id;
		slot->gen = p->req.gen;
	}
	ring->hdr.sq_submitted++;
	atomic64_inc(&chan->ring_requests);
	if (in->op == S4FS_OP_READPAGE)
		atomic64_inc(&chan->ring_readpages);
	smp_store_release(&ring->hdr.sq_tail, tail + 1);
	mutex_unlock(&chan->sq_mutex);

	wake_up_interruptible(&chan->poll_wq);

	err = wait_for_completion_killable(&p->done);
	if (err) {
		spin_lock_irqsave(&chan->lock, flags);
		list_del_init(&p->list);
		spin_unlock_irqrestore(&chan->lock, flags);
		kvfree(p);
		return err;
	}

	memcpy(out, &p->resp, s4fs_resp_copy_bytes(&p->resp));
	err = p->resp.err ? -p->resp.err : 0;
	kvfree(p);
	return err;
}

static int s4fs_submit(struct super_block *sb, const struct s4fs_req *in, struct s4fs_resp *out)
{
	struct s4fs_channel *chan = sb->s_fs_info;
	struct s4fs_pending *p;
	unsigned long flags;
	int err;

	if (!chan)
		return -EIO;
	/* Pairs with the release in RING_SETUP. */
	if (smp_load_acquire(&chan->ring_enabled))
		return s4fs_submit_ring(chan, in, out);

	p = kvzalloc(sizeof(*p), GFP_KERNEL);
	if (!p)
		return -ENOMEM;

	p->req = *in;
	init_completion(&p->done);

	spin_lock_irqsave(&chan->lock, flags);
	if (!chan->ready) {
		spin_unlock_irqrestore(&chan->lock, flags);
		kvfree(p);
		return -EIO;
	}
	/* The ring may have started since the check above. Nothing reads queued then. */
	if (chan->ring_enabled) {
		spin_unlock_irqrestore(&chan->lock, flags);
		kvfree(p);
		return s4fs_submit_ring(chan, in, out);
	}
	p->req.id = ++chan->next_id;
	p->req.gen = chan->gen;
	list_add_tail(&p->list, &chan->queued);
	spin_unlock_irqrestore(&chan->lock, flags);

	wake_up_interruptible(&chan->poll_wq);

	err = wait_for_completion_killable(&p->done);
	if (err) {
		spin_lock_irqsave(&chan->lock, flags);
		list_del_init(&p->list);
		spin_unlock_irqrestore(&chan->lock, flags);
		kvfree(p);
		return err;
	}

	if (p->resubmit) {
		kvfree(p);
		return s4fs_submit_ring(chan, in, out);
	}
	*out = p->resp;
	err = p->resp.err ? -p->resp.err : 0;
	kvfree(p);
	return err;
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
	INIT_LIST_HEAD(&chan->extents);
	INIT_LIST_HEAD(&chan->queued);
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
	unsigned long flags;
	__poll_t mask = 0;

	if (!chan)
		return EPOLLERR;

	poll_wait(file, &chan->poll_wq, wait);
	spin_lock_irqsave(&chan->lock, flags);
	if (chan->ring_enabled && chan->ring) {
		u32 head = smp_load_acquire(&chan->ring->hdr.sq_head);
		u32 tail = READ_ONCE(chan->ring->hdr.sq_tail);

		if (tail != head || !chan->ready)
			mask |= EPOLLIN | EPOLLRDNORM;
	} else if (!list_empty(&chan->queued) || !chan->ready) {
		mask |= EPOLLIN | EPOLLRDNORM;
	}
	spin_unlock_irqrestore(&chan->lock, flags);
	return mask;
}

static ssize_t s4fs_dev_read(struct file *file, char __user *buf, size_t count, loff_t *ppos)
{
	struct s4fs_channel *chan = file->private_data;
	struct s4fs_pending *p;
	struct s4fs_req *copy;
	unsigned long flags;
	int ret;

	if (!chan)
		return -EIO;
	if (count < sizeof(*copy))
		return -EINVAL;

	if (file->f_flags & O_NONBLOCK) {
		bool empty;

		spin_lock_irqsave(&chan->lock, flags);
		empty = list_empty(&chan->queued) && chan->ready;
		spin_unlock_irqrestore(&chan->lock, flags);
		if (empty)
			return -EAGAIN;
	}

	ret = wait_event_interruptible(chan->poll_wq, ({
		bool has_req;
		spin_lock_irqsave(&chan->lock, flags);
		has_req = !list_empty(&chan->queued) || !chan->ready;
		spin_unlock_irqrestore(&chan->lock, flags);
		has_req;
	}));
	if (ret)
		return ret;

	copy = kvmalloc(sizeof(*copy), GFP_KERNEL);
	if (!copy)
		return -ENOMEM;

	spin_lock_irqsave(&chan->lock, flags);
	if (!chan->ready || list_empty(&chan->queued)) {
		spin_unlock_irqrestore(&chan->lock, flags);
		kvfree(copy);
		return 0;
	}
	p = list_first_entry(&chan->queued, struct s4fs_pending, list);
	list_move_tail(&p->list, &chan->inflight);
	*copy = p->req;
	spin_unlock_irqrestore(&chan->lock, flags);

	if (copy_to_user(buf, copy, sizeof(*copy))) {
		kvfree(copy);
		return -EFAULT;
	}
	kvfree(copy);
	return sizeof(*copy);
}

static ssize_t s4fs_dev_write(struct file *file, const char __user *buf, size_t count, loff_t *ppos)
{
	struct s4fs_channel *chan = file->private_data;
	struct s4fs_resp *resp;
	struct s4fs_pending *p, *tmp;
	unsigned long flags;
	ssize_t ret = sizeof(*resp);

	if (!chan)
		return -EIO;
	if (count < sizeof(*resp))
		return -EINVAL;
	resp = kvmalloc(sizeof(*resp), GFP_KERNEL);
	if (!resp)
		return -ENOMEM;
	if (copy_from_user(resp, buf, sizeof(*resp))) {
		kvfree(resp);
		return -EFAULT;
	}

	spin_lock_irqsave(&chan->lock, flags);
	if (!chan->ready || resp->gen != chan->gen) {
		spin_unlock_irqrestore(&chan->lock, flags);
		kvfree(resp);
		return -ESTALE;
	}
	list_for_each_entry_safe(p, tmp, &chan->inflight, list) {
		if (p->req.id == resp->id) {
			list_del_init(&p->list);
			p->resp = *resp;
			p->completed = true;
			complete(&p->done);
			break;
		}
	}
	spin_unlock_irqrestore(&chan->lock, flags);
	kvfree(resp);
	return ret;
}

static int s4fs_dev_mmap(struct file *file, struct vm_area_struct *vma)
{
	struct s4fs_channel *chan = file->private_data;
	unsigned long len = vma->vm_end - vma->vm_start;

	if (!chan || !smp_load_acquire(&chan->ring_enabled))
		return -EINVAL;
	if (vma->vm_pgoff != 0 || len > chan->ring_size)
		return -EINVAL;
	return remap_vmalloc_range(vma, chan->ring, 0);
}

static long s4fs_dev_ioctl(struct file *file, unsigned int cmd, unsigned long arg)
{
	struct s4fs_channel *chan = file->private_data;
	unsigned long flags;

	if (!chan)
		return -EIO;

	switch (cmd) {
	case S4FS_IOC_RING_SETUP: {
		size_t sz = PAGE_ALIGN(sizeof(struct s4fs_ring));
		struct s4fs_ring *ring;
		struct s4fs_pending *p, *tmp;
		__u64 out_sz = sz;

		mutex_lock(&chan->sq_mutex);
		if (!chan->ring) {
			ring = vmalloc_user(sz);
			if (!ring) {
				mutex_unlock(&chan->sq_mutex);
				return -ENOMEM;
			}
			ring->hdr.magic = S4FS_RING_MAGIC;
			ring->hdr.version = S4FS_RING_VERSION;
			ring->hdr.slots = S4FS_RING_SLOTS;
			ring->hdr.gen = chan->gen;
			spin_lock_irqsave(&chan->lock, flags);
			chan->ring = ring;
			chan->ring_size = sz;
			/* Publish the initialized ring to readers that hold no lock. */
			smp_store_release(&chan->ring_enabled, true);
			/* Have each request queued before the ring enter it again. */
			list_for_each_entry_safe(p, tmp, &chan->queued, list) {
				list_del_init(&p->list);
				p->resubmit = true;
				complete(&p->done);
			}
			spin_unlock_irqrestore(&chan->lock, flags);
		}
		mutex_unlock(&chan->sq_mutex);
		if (copy_to_user((void __user *)arg, &out_sz, sizeof(out_sz)))
			return -EFAULT;
		return 0;
	}
	case S4FS_IOC_RING_KICK: {
		struct s4fs_ring *ring;
		u32 cq_head, cq_tail;

		if (!smp_load_acquire(&chan->ring_enabled))
			return -EINVAL;
		ring = chan->ring;

		cq_head = READ_ONCE(ring->hdr.cq_head);
		cq_tail = smp_load_acquire(&ring->hdr.cq_tail);

		while (cq_head != cq_tail) {
			struct s4fs_resp *resp = &ring->cq[cq_head & S4FS_RING_MASK];
			struct s4fs_pending *p, *tmp;

			spin_lock_irqsave(&chan->lock, flags);
			if (chan->ready && resp->gen == chan->gen) {
				list_for_each_entry_safe(p, tmp, &chan->inflight, list) {
					if (p->req.id == resp->id) {
						list_del_init(&p->list);
						memcpy(&p->resp, resp, s4fs_resp_copy_bytes(resp));
						p->completed = true;
						complete(&p->done);
						break;
					}
				}
			}
			spin_unlock_irqrestore(&chan->lock, flags);
			cq_head++;
			ring->hdr.cq_completed++;
		}
		smp_store_release(&ring->hdr.cq_head, cq_head);
		wake_up_interruptible_all(&chan->ring_wq);
		return 0;
	}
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
	.read           = s4fs_dev_read,
	.write          = s4fs_dev_write,
	.mmap           = s4fs_dev_mmap,
	.unlocked_ioctl = s4fs_dev_ioctl,
};

static struct miscdevice s4fs_misc = {
	.minor = MISC_DYNAMIC_MINOR,
	.name  = "s4fs",
	.fops  = &s4fs_dev_fops,
};

/*
 * s4fs_fill_folio reads the locked folio's file contents, zeroes the rest of
 * it and marks it up to date. The folio stays locked.
 */
static int s4fs_fill_folio(struct inode *inode, struct folio *folio)
{
	struct s4fs_req *req;
	struct s4fs_resp *resp;
	void *kaddr;
	int err;

	req = kvzalloc(sizeof(*req), GFP_KERNEL);
	resp = kvmalloc(sizeof(*resp), GFP_KERNEL);
	if (!req || !resp) {
		kvfree(req);
		kvfree(resp);
		return -ENOMEM;
	}

	req->inode = inode->i_ino;
	req->offset = folio_pos(folio);
	req->op = S4FS_OP_READPAGE;
	req->size = min_t(u32, folio_size(folio), S4FS_MAX_PAGE_DATA);

	{
		u32 direct_len = 0;
		int derr = s4fs_try_direct_read(inode->i_sb->s_fs_info,
						req->inode, req->offset,
						resp->data, req->size, &direct_len);
		if (derr == 0) {
			resp->flags = S4FS_FLAG_CACHEABLE;
			resp->data_len = direct_len;
			err = 0;
		} else if (derr != -ENOENT) {
			err = derr;
			resp->flags = 0;
		} else {
			err = s4fs_submit(inode->i_sb, req, resp);
		}
	}
	if (err || !(resp->flags & S4FS_FLAG_CACHEABLE)) {
		kvfree(req);
		kvfree(resp);
		return err ? err : -EIO;
	}

	kaddr = kmap_local_folio(folio, 0);
	memset(kaddr, 0, folio_size(folio));
	memcpy(kaddr, resp->data, min_t(u32, resp->data_len, folio_size(folio)));
	kunmap_local(kaddr);
	kvfree(req);
	kvfree(resp);

	folio_mark_uptodate(folio);
	return 0;
}

static int s4fs_read_folio(struct file *file, struct folio *folio)
{
	int err = s4fs_fill_folio(folio->mapping->host, folio);

	folio_unlock(folio);
	return err;
}

static void s4fs_readahead(struct readahead_control *rac)
{
	struct inode *inode = rac->mapping->host;
	struct s4fs_req *req;
	struct s4fs_resp *resp;
	struct folio *folios[32];
	unsigned int nr;

	req = kvzalloc(sizeof(*req), GFP_KERNEL);
	resp = kvmalloc(sizeof(*resp), GFP_KERNEL);
	if (!req || !resp) {
		kvfree(req);
		kvfree(resp);
		return;
	}

	while ((nr = readahead_count(rac)) > 0) {
		unsigned int batch = 0, i;
		loff_t start_pos = 0;
		u32 total = 0, off = 0;
		int err;

		while (batch < 32 && total < S4FS_MAX_PAGE_DATA) {
			struct folio *f = readahead_folio(rac);

			if (!f)
				break;
			if (batch == 0)
				start_pos = folio_pos(f);
			else if (folio_pos(f) != start_pos + total) {
				folio_unlock(f);
				break;
			}
			if (total + folio_size(f) > S4FS_MAX_PAGE_DATA) {
				folio_unlock(f);
				break;
			}
			folios[batch++] = f;
			total += folio_size(f);
		}
		if (!batch)
			break;

		req->inode = inode->i_ino;
		req->offset = start_pos;
		req->op = S4FS_OP_READPAGE;
		req->size = total;
		{
			u32 direct_len = 0;
			int derr = s4fs_try_direct_read(inode->i_sb->s_fs_info,
							req->inode, req->offset,
							resp->data, req->size, &direct_len);
			if (derr == 0) {
				resp->flags = S4FS_FLAG_CACHEABLE;
				resp->data_len = direct_len;
				err = 0;
			} else if (derr != -ENOENT) {
				err = derr;
				resp->flags = 0;
			} else {
				err = s4fs_submit(inode->i_sb, req, resp);
			}
		}
		for (i = 0; i < batch; i++) {
			struct folio *f = folios[i];
			size_t flen = folio_size(f);

			if (!err && (resp->flags & S4FS_FLAG_CACHEABLE)) {
				void *kaddr = kmap_local_folio(f, 0);
				u32 copy_len = off < resp->data_len
					? min_t(u32, resp->data_len - off, flen)
					: 0;

				memset(kaddr, 0, flen);
				if (copy_len)
					memcpy(kaddr, resp->data + off, copy_len);
				kunmap_local(kaddr);
				folio_mark_uptodate(f);
			}
			off += flen;
			folio_unlock(f);
		}
	}
	kvfree(req);
	kvfree(resp);
}

static int s4fs_writepages(struct address_space *mapping, struct writeback_control *wbc)
{
	struct inode *inode = mapping->host;
	struct folio_batch fbatch;
	struct s4fs_req *req;
	struct s4fs_resp *resp;
	pgoff_t index = wbc->range_start >> PAGE_SHIFT;
	pgoff_t end = wbc->range_end >> PAGE_SHIFT;
	loff_t isize = i_size_read(inode);
	int err = 0;

	req = kvzalloc(sizeof(*req), GFP_KERNEL);
	resp = kvmalloc(sizeof(*resp), GFP_KERNEL);
	if (!req || !resp) {
		kvfree(req);
		kvfree(resp);
		return -ENOMEM;
	}

	folio_batch_init(&fbatch);
	while (index <= end) {
		unsigned int nr, i = 0;

		nr = filemap_get_folios_tag(mapping, &index, end, PAGECACHE_TAG_DIRTY, &fbatch);
		if (!nr)
			break;
		while (i < nr && !err) {
			struct folio *batch[32];
			unsigned int bcnt = 0, j;
			loff_t start_pos = 0;
			u32 total = 0;

			while (i < nr && bcnt < 32) {
				struct folio *folio = fbatch.folios[i];
				loff_t pos;
				u32 flen;

				folio_lock(folio);
				if (!folio_clear_dirty_for_io(folio)) {
					folio_unlock(folio);
					i++;
					continue;
				}
				pos = folio_pos(folio);
				if (pos >= isize) {
					folio_unlock(folio);
					i++;
					continue;
				}
				flen = min_t(u32, min_t(loff_t, isize - pos, folio_size(folio)), S4FS_MAX_PAGE_DATA);
				if (bcnt > 0 && (pos != start_pos + total || total + flen > S4FS_MAX_PAGE_DATA)) {
					folio_redirty_for_writepage(wbc, folio);
					folio_unlock(folio);
					break;
				}
				if (bcnt == 0)
					start_pos = pos;
				folio_start_writeback(folio);
				{
					void *kaddr = kmap_local_folio(folio, 0);

					memcpy(req->data + total, kaddr, flen);
					kunmap_local(kaddr);
				}
				total += flen;
				batch[bcnt++] = folio;
				i++;
			}
			if (bcnt > 0) {
				req->inode = inode->i_ino;
				req->offset = start_pos;
				req->op = S4FS_OP_WRITEPAGE;
				req->size = total;
				err = s4fs_submit(inode->i_sb, req, resp);
				for (j = 0; j < bcnt; j++) {
					folio_end_writeback(batch[j]);
					if (err)
						mapping_set_error(mapping, err);
					folio_unlock(batch[j]);
				}
			}
		}
		folio_batch_release(&fbatch);
		if (err)
			break;
	}
	kvfree(req);
	kvfree(resp);
	return err;
}

static int s4fs_fsync(struct file *file, loff_t start, loff_t end, int datasync)
{
	struct inode *inode = file_inode(file);
	struct s4fs_req *req;
	struct s4fs_resp *resp;
	int err;

	err = file_write_and_wait_range(file, start, end);
	if (err)
		return err;

	req = kvzalloc(sizeof(*req), GFP_KERNEL);
	resp = kvmalloc(sizeof(*resp), GFP_KERNEL);
	if (!req || !resp) {
		kvfree(req);
		kvfree(resp);
		return -ENOMEM;
	}

	req->inode = inode->i_ino;
	req->op = S4FS_OP_FSYNC;
	err = s4fs_submit(inode->i_sb, req, resp);
	kvfree(req);
	kvfree(resp);
	return err;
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
			err = s4fs_fill_folio(inode, folio);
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
};

static int s4fs_setattr(struct mnt_idmap *idmap, struct dentry *dentry, struct iattr *attr)
{
	struct inode *inode = d_inode(dentry);
	int err;

	err = setattr_prepare(idmap, dentry, attr);
	if (err)
		return err;

	if (attr->ia_valid & ATTR_SIZE) {
		struct s4fs_req *req = kvzalloc(sizeof(*req), GFP_KERNEL);
		struct s4fs_resp *resp = kvmalloc(sizeof(*resp), GFP_KERNEL);

		if (!req || !resp) {
			kfree(req);
			kfree(resp);
			return -ENOMEM;
		}
		req->inode = inode->i_ino;
		req->op = S4FS_OP_TRUNCATE;
		req->offset = attr->ia_size;
		err = s4fs_submit(inode->i_sb, req, resp);
		kvfree(req);
		kvfree(resp);
		if (err)
			return err;
		truncate_setsize(inode, attr->ia_size);
	}
	setattr_copy(idmap, inode, attr);
	return 0;
}

static const char *s4fs_get_link(struct dentry *dentry, struct inode *inode,
				 struct delayed_call *done)
{
	struct s4fs_req *req;
	struct s4fs_resp *resp;
	char *link;
	u32 len;
	int err;

	if (!dentry)
		return ERR_PTR(-ECHILD);

	req = kvzalloc(sizeof(*req), GFP_KERNEL);
	resp = kvmalloc(sizeof(*resp), GFP_KERNEL);
	if (!req || !resp) {
		kvfree(req);
		kvfree(resp);
		return ERR_PTR(-ENOMEM);
	}

	req->inode = inode->i_ino;
	req->op = S4FS_OP_READLINK;
	err = s4fs_submit(inode->i_sb, req, resp);
	if (err) {
		kvfree(req);
		kvfree(resp);
		return ERR_PTR(err);
	}
	len = min_t(u32, resp->data_len, S4FS_MAX_PAGE_DATA - 1);
	link = kmalloc(len + 1, GFP_KERNEL);
	if (!link) {
		kvfree(req);
		kvfree(resp);
		return ERR_PTR(-ENOMEM);
	}
	memcpy(link, resp->data, len);
	link[len] = '\0';
	kvfree(req);
	kvfree(resp);
	set_delayed_call(done, kfree_link, link);
	return link;
}

static const struct inode_operations s4fs_symlink_iops = {
	.get_link = s4fs_get_link,
};

static const struct inode_operations s4fs_file_iops = {
	.setattr = s4fs_setattr,
};

static int s4fs_file_flush(struct file *file, fl_owner_t id)
{
	if (file->f_mode & FMODE_WRITE)
		return filemap_write_and_wait(file->f_mapping);
	return 0;
}

static const struct file_operations s4fs_file_ops = {
	.llseek      = generic_file_llseek,
	.read_iter   = generic_file_read_iter,
	.write_iter  = generic_file_write_iter,
	.mmap        = generic_file_mmap,
	.flush       = s4fs_file_flush,
	.fsync       = s4fs_fsync,
	.splice_read = filemap_splice_read,
};

static const struct inode_operations s4fs_dir_iops;
static const struct file_operations s4fs_dir_fops;

static struct inode *s4fs_make_inode(struct super_block *sb, umode_t mode, u64 ino, u64 size)
{
	struct inode *inode = new_inode(sb);

	if (!inode)
		return NULL;
	inode->i_ino = ino;
	inode_init_owner(&nop_mnt_idmap, inode, NULL, mode);
	i_size_write(inode, size);
	inode->i_mapping->a_ops = &s4fs_aops;
	if (S_ISDIR(mode)) {
		inode->i_op = &s4fs_dir_iops;
		inode->i_fop = &s4fs_dir_fops;
		set_nlink(inode, 2);
	} else if (S_ISLNK(mode)) {
		inode->i_op = &s4fs_symlink_iops;
	} else {
		inode->i_op = &s4fs_file_iops;
		inode->i_fop = &s4fs_file_ops;
	}
	return inode;
}

static struct dentry *s4fs_lookup(struct inode *dir, struct dentry *dentry, unsigned int flags)
{
	struct s4fs_req *req;
	struct s4fs_resp *resp;
	struct inode *inode = NULL;
	int err;

	if (dentry->d_name.len >= S4FS_MAX_NAME)
		return ERR_PTR(-ENAMETOOLONG);

	req = kvzalloc(sizeof(*req), GFP_KERNEL);
	resp = kvmalloc(sizeof(*resp), GFP_KERNEL);
	if (!req || !resp) {
		kvfree(req);
		kvfree(resp);
		return ERR_PTR(-ENOMEM);
	}

	req->inode = dir->i_ino;
	req->op = S4FS_OP_LOOKUP;
	req->name_len = dentry->d_name.len;
	memcpy(req->name, dentry->d_name.name, dentry->d_name.len);

	err = s4fs_submit(dir->i_sb, req, resp);
	if (!err) {
		inode = s4fs_make_inode(dir->i_sb, resp->mode, resp->inode, resp->size);
		if (!inode)
			err = -ENOMEM;
	}
	kvfree(req);
	kvfree(resp);

	if (err == -ENOENT)
		return d_splice_alias(NULL, dentry);
	if (err)
		return ERR_PTR(err);
	return d_splice_alias(inode, dentry);
}

#if LINUX_VERSION_CODE >= KERNEL_VERSION(7, 0, 0)
static int s4fs_create(struct mnt_idmap *idmap, struct inode *dir,
		       struct dentry *dentry, umode_t mode)
#else
static int s4fs_create(struct mnt_idmap *idmap, struct inode *dir,
		       struct dentry *dentry, umode_t mode, bool excl)
#endif
{
	struct s4fs_req *req;
	struct s4fs_resp *resp;
	struct inode *inode;
	int err;

	if (dentry->d_name.len >= S4FS_MAX_NAME)
		return -ENAMETOOLONG;

	req = kvzalloc(sizeof(*req), GFP_KERNEL);
	resp = kvmalloc(sizeof(*resp), GFP_KERNEL);
	if (!req || !resp) {
		kvfree(req);
		kvfree(resp);
		return -ENOMEM;
	}

	req->inode = dir->i_ino;
	req->op = S4FS_OP_CREATE;
	req->mode = mode & 07777;
	req->name_len = dentry->d_name.len;
	memcpy(req->name, dentry->d_name.name, dentry->d_name.len);

	err = s4fs_submit(dir->i_sb, req, resp);
	if (!err) {
		inode = s4fs_make_inode(dir->i_sb, S_IFREG | (mode & 07777), resp->inode, resp->size);
		if (!inode)
			err = -ENOMEM;
		else
			d_instantiate(dentry, inode);
	}
	kvfree(req);
	kvfree(resp);
	return err;
}

static struct dentry *s4fs_mkdir(struct mnt_idmap *idmap, struct inode *dir,
				 struct dentry *dentry, umode_t mode)
{
	struct s4fs_req *req;
	struct s4fs_resp *resp;
	struct inode *inode;
	int err;

	if (dentry->d_name.len >= S4FS_MAX_NAME)
		return ERR_PTR(-ENAMETOOLONG);

	req = kvzalloc(sizeof(*req), GFP_KERNEL);
	resp = kvmalloc(sizeof(*resp), GFP_KERNEL);
	if (!req || !resp) {
		kvfree(req);
		kvfree(resp);
		return ERR_PTR(-ENOMEM);
	}

	req->inode = dir->i_ino;
	req->op = S4FS_OP_MKDIR;
	req->mode = mode & 07777;
	req->name_len = dentry->d_name.len;
	memcpy(req->name, dentry->d_name.name, dentry->d_name.len);

	err = s4fs_submit(dir->i_sb, req, resp);
	if (!err) {
		inode = s4fs_make_inode(dir->i_sb, S_IFDIR | (mode & 07777), resp->inode, 0);
		if (!inode)
			err = -ENOMEM;
		else
			d_instantiate(dentry, inode);
	}
	kvfree(req);
	kvfree(resp);
	return err ? ERR_PTR(err) : NULL;
}

static int s4fs_unlink(struct inode *dir, struct dentry *dentry)
{
	struct s4fs_req *req;
	struct s4fs_resp *resp;
	int err;

	if (dentry->d_name.len >= S4FS_MAX_NAME)
		return -ENAMETOOLONG;

	req = kvzalloc(sizeof(*req), GFP_KERNEL);
	resp = kvmalloc(sizeof(*resp), GFP_KERNEL);
	if (!req || !resp) {
		kvfree(req);
		kvfree(resp);
		return -ENOMEM;
	}

	req->inode = dir->i_ino;
	req->op = S4FS_OP_UNLINK;
	req->name_len = dentry->d_name.len;
	memcpy(req->name, dentry->d_name.name, dentry->d_name.len);

	err = s4fs_submit(dir->i_sb, req, resp);
	kvfree(req);
	kvfree(resp);
	return err;
}

static int s4fs_rename(struct mnt_idmap *idmap, struct inode *old_dir,
		       struct dentry *old_dentry, struct inode *new_dir,
		       struct dentry *new_dentry, unsigned int flags)
{
	struct s4fs_req *req;
	struct s4fs_resp *resp;
	int err;

	if (flags)
		return -EINVAL;
	if (old_dentry->d_name.len >= S4FS_MAX_NAME || new_dentry->d_name.len >= S4FS_MAX_NAME)
		return -ENAMETOOLONG;

	req = kvzalloc(sizeof(*req), GFP_KERNEL);
	resp = kvmalloc(sizeof(*resp), GFP_KERNEL);
	if (!req || !resp) {
		kvfree(req);
		kvfree(resp);
		return -ENOMEM;
	}

	req->inode = old_dir->i_ino;
	req->offset = new_dir->i_ino;
	req->op = S4FS_OP_RENAME;
	req->name_len = old_dentry->d_name.len;
	memcpy(req->name, old_dentry->d_name.name, old_dentry->d_name.len);
	req->size = new_dentry->d_name.len;
	memcpy(req->data, new_dentry->d_name.name, new_dentry->d_name.len);

	err = s4fs_submit(old_dir->i_sb, req, resp);
	kvfree(req);
	kvfree(resp);
	return err;
}

static int s4fs_readdir(struct file *file, struct dir_context *ctx)
{
	struct inode *dir = file_inode(file);
	struct s4fs_req *req;
	struct s4fs_resp *resp;
	u32 off = 0;
	u64 idx = 0;
	int err;

	if (!dir_emit_dots(file, ctx))
		return 0;

	req = kvzalloc(sizeof(*req), GFP_KERNEL);
	resp = kvmalloc(sizeof(*resp), GFP_KERNEL);
	if (!req || !resp) {
		kvfree(req);
		kvfree(resp);
		return -ENOMEM;
	}

	req->inode = dir->i_ino;
	req->op = S4FS_OP_READDIR;
	err = s4fs_submit(dir->i_sb, req, resp);
	if (!err) {
		while (off + 2 < resp->data_len && off < S4FS_MAX_PAGE_DATA) {
			u8 dtype = resp->data[off++];
			u8 nlen = resp->data[off++];

			if (off + nlen > resp->data_len)
				break;
			if (idx + 2 >= ctx->pos) {
				if (!dir_emit(ctx, (const char *)&resp->data[off], nlen,
					      S4FS_ROOT_INO + idx + 1, dtype))
					break;
				ctx->pos = idx + 3;
			}
			off += nlen;
			idx++;
		}
	}
	kvfree(req);
	kvfree(resp);
	return err;
}

static const struct inode_operations s4fs_dir_iops = {
	.lookup = s4fs_lookup,
	.create = s4fs_create,
	.mkdir  = s4fs_mkdir,
	.unlink = s4fs_unlink,
	.rmdir  = s4fs_unlink,
	.rename = s4fs_rename,
};

static const struct file_operations s4fs_dir_fops = {
	.llseek         = generic_file_llseek,
	.read           = generic_read_dir,
	.iterate_shared = s4fs_readdir,
	.fsync          = s4fs_fsync,
};

static int s4fs_sync_fs(struct super_block *sb, int wait)
{
	struct s4fs_req *req;
	struct s4fs_resp *resp;
	int err;

	if (!wait || sb_rdonly(sb))
		return 0;

	req = kvzalloc(sizeof(*req), GFP_KERNEL);
	resp = kvmalloc(sizeof(*resp), GFP_KERNEL);
	if (!req || !resp) {
		kvfree(req);
		kvfree(resp);
		return -ENOMEM;
	}
	req->inode = S4FS_ROOT_INO;
	req->op = S4FS_OP_FSYNC;
	err = s4fs_submit(sb, req, resp);
	kvfree(req);
	kvfree(resp);
	return err;
}

static const struct super_operations s4fs_sops = {
	.statfs  = simple_statfs,
	.sync_fs = s4fs_sync_fs,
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

	if (super_setup_bdi(sb)) {
		sb->s_fs_info = NULL;
		s4fs_chan_put(chan);
		return -ENOMEM;
	}

	root = s4fs_make_inode(sb, S_IFDIR | 0755, S4FS_ROOT_INO, 0);
	if (!root) {
		sb->s_fs_info = NULL;
		s4fs_chan_put(chan);
		return -ENOMEM;
	}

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
	if (chan)
		s4fs_chan_put(chan);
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

	err = misc_register(&s4fs_misc);
	if (err)
		return err;

	err = register_filesystem(&s4fs_fs_type);
	if (err) {
		misc_deregister(&s4fs_misc);
		return err;
	}
	return 0;
}

static void __exit s4fs_exit(void)
{
	unregister_filesystem(&s4fs_fs_type);
	misc_deregister(&s4fs_misc);
}

module_init(s4fs_init);
module_exit(s4fs_exit);

MODULE_LICENSE("GPL");
MODULE_AUTHOR("Aperture Robotics");
MODULE_DESCRIPTION("Spacewave OS high-performance multi-mount read/write page-cache UnixFS kernel filesystem");
