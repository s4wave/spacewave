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
#include <linux/backing-dev.h>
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
};

struct s4fs_channel {
	refcount_t refcnt;
	spinlock_t lock;
	struct mutex sq_mutex;
	bool ready;
	bool ring_enabled;
	fl_owner_t owner;
	u64 gen;
	u64 next_id;
	struct s4fs_ring *ring;
	size_t ring_size;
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

static void s4fs_chan_put(struct s4fs_channel *chan)
{
	if (chan && refcount_dec_and_test(&chan->refcnt)) {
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
	wake_up_interruptible_all(&chan->poll_wq);
	wake_up_interruptible_all(&chan->ring_wq);
}

static int s4fs_submit_ring(struct s4fs_channel *chan, const struct s4fs_req *in,
			    struct s4fs_resp *out)
{
	struct s4fs_pending *p;
	struct s4fs_ring *ring = chan->ring;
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
	if (READ_ONCE(chan->ring_enabled))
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
	mutex_init(&chan->sq_mutex);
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

	if (!chan || !chan->ring)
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
		bool migrated = false;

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
			WRITE_ONCE(chan->ring_enabled, true);
			/* Migrate any requests queued before ring setup into SQ. */
			list_for_each_entry_safe(p, tmp, &chan->queued, list) {
				u32 tail = READ_ONCE(ring->hdr.sq_tail);
				u32 head = READ_ONCE(ring->hdr.sq_head);

				if ((u32)(tail - head) >= S4FS_RING_SLOTS)
					break;
				memcpy(&ring->sq[tail & S4FS_RING_MASK], &p->req,
				       s4fs_req_copy_bytes(&p->req));
				ring->hdr.sq_submitted++;
				smp_store_release(&ring->hdr.sq_tail, tail + 1);
				list_move_tail(&p->list, &chan->inflight);
				migrated = true;
			}
			spin_unlock_irqrestore(&chan->lock, flags);
		}
		mutex_unlock(&chan->sq_mutex);
		if (migrated)
			wake_up_interruptible(&chan->poll_wq);
		if (copy_to_user((void __user *)arg, &out_sz, sizeof(out_sz)))
			return -EFAULT;
		return 0;
	}
	case S4FS_IOC_RING_KICK: {
		struct s4fs_ring *ring = chan->ring;
		u32 cq_head, cq_tail;

		if (!ring || !READ_ONCE(chan->ring_enabled))
			return -EINVAL;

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

static int s4fs_read_folio(struct file *file, struct folio *folio)
{
	struct inode *inode = folio->mapping->host;
	struct s4fs_req *req;
	struct s4fs_resp *resp;
	void *kaddr;
	int err;

	req = kvzalloc(sizeof(*req), GFP_KERNEL);
	resp = kvmalloc(sizeof(*resp), GFP_KERNEL);
	if (!req || !resp) {
		kvfree(req);
		kvfree(resp);
		folio_unlock(folio);
		return -ENOMEM;
	}

	req->inode = inode->i_ino;
	req->offset = folio_pos(folio);
	req->op = S4FS_OP_READPAGE;
	req->size = min_t(u32, folio_size(folio), S4FS_MAX_PAGE_DATA);

	err = s4fs_submit(inode->i_sb, req, resp);
	if (err || !(resp->flags & S4FS_FLAG_CACHEABLE)) {
		kvfree(req);
		kvfree(resp);
		folio_unlock(folio);
		return err ? err : -EIO;
	}

	kaddr = kmap_local_folio(folio, 0);
	memset(kaddr, 0, folio_size(folio));
	memcpy(kaddr, resp->data, min_t(u32, resp->data_len, folio_size(folio)));
	kunmap_local(kaddr);
	kvfree(req);
	kvfree(resp);

	folio_mark_uptodate(folio);
	folio_unlock(folio);
	return 0;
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
		err = s4fs_submit(inode->i_sb, req, resp);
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

static int s4fs_write_end(const struct kiocb *iocb, struct address_space *mapping,
			  loff_t pos, unsigned int len, unsigned int copied,
			  struct folio *folio, void *fsdata)
{
	struct inode *inode = mapping->host;
	loff_t last_pos = pos + copied;

	if (copied < len && !folio_test_uptodate(folio)) {
		size_t from = offset_in_folio(folio, pos);
		folio_zero_segment(folio, from + copied, from + len);
	}
	if (!folio_test_uptodate(folio))
		folio_mark_uptodate(folio);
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
	.write_begin = simple_write_begin,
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

static int s4fs_create(struct mnt_idmap *idmap, struct inode *dir,
		       struct dentry *dentry, umode_t mode)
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
