// SPDX-License-Identifier: GPL-2.0
/*
 * s4fs.c - High-performance read/write page-cache-backed Linux kernel
 * filesystem for Spacewave OS.
 *
 * Implements the kernel side of db/unixfs/s4fs/S4FSProtocol.tla:
 *   - Concurrent multi-request queue over /dev/s4fs (no single-channel stall).
 *   - Session generation counter bumped on every reconnect (stale replies ignored).
 *   - Disconnect draining: closing /dev/s4fs immediately wakes every pending
 *     kernel waiter (read, writeback, or fsync) with -EIO so a userspace crash
 *     never deadlocks a caller.
 *   - High-performance page cache for both reads and buffered writes: writes
 *     land in the Linux page cache and flush via writeback/fsync barriers.
 *   - Supports both read/write mounts (default, e.g. /data and containers) and
 *     read-only mounts (-o ro, e.g. frozen system roots).
 */
#include <linux/fs.h>
#include <linux/fs_context.h>
#include <linux/init.h>
#include <linux/list.h>
#include <linux/miscdevice.h>
#include <linux/mm.h>
#include <linux/module.h>
#include <linux/pagemap.h>
#include <linux/slab.h>
#include <linux/spinlock.h>
#include <linux/uaccess.h>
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
	spinlock_t lock;
	bool ready;
	u64 gen;
	u64 next_id;
	struct list_head queued;
	struct list_head inflight;
	wait_queue_head_t poll_wq;
};

static struct s4fs_channel s4fs_chan;

static int s4fs_submit(const struct s4fs_req *in, struct s4fs_resp *out)
{
	struct s4fs_pending *p;
	unsigned long flags;
	int err;

	p = kzalloc(sizeof(*p), GFP_KERNEL);
	if (!p)
		return -ENOMEM;

	p->req = *in;
	init_completion(&p->done);

	spin_lock_irqsave(&s4fs_chan.lock, flags);
	if (!s4fs_chan.ready) {
		spin_unlock_irqrestore(&s4fs_chan.lock, flags);
		kfree(p);
		return -EIO;
	}
	p->req.id = ++s4fs_chan.next_id;
	p->req.gen = s4fs_chan.gen;
	list_add_tail(&p->list, &s4fs_chan.queued);
	spin_unlock_irqrestore(&s4fs_chan.lock, flags);

	wake_up_interruptible(&s4fs_chan.poll_wq);

	err = wait_for_completion_killable(&p->done);
	if (err) {
		spin_lock_irqsave(&s4fs_chan.lock, flags);
		list_del_init(&p->list);
		spin_unlock_irqrestore(&s4fs_chan.lock, flags);
		kfree(p);
		return err;
	}

	*out = p->resp;
	err = p->resp.err ? -p->resp.err : 0;
	kfree(p);
	return err;
}

static int s4fs_dev_open(struct inode *inode, struct file *file)
{
	unsigned long flags;

	spin_lock_irqsave(&s4fs_chan.lock, flags);
	if (s4fs_chan.ready) {
		spin_unlock_irqrestore(&s4fs_chan.lock, flags);
		return -EBUSY;
	}
	s4fs_chan.gen++;
	s4fs_chan.ready = true;
	spin_unlock_irqrestore(&s4fs_chan.lock, flags);
	return 0;
}

static int s4fs_dev_release(struct inode *inode, struct file *file)
{
	struct s4fs_pending *p, *tmp;
	unsigned long flags;

	spin_lock_irqsave(&s4fs_chan.lock, flags);
	s4fs_chan.ready = false;
	list_for_each_entry_safe(p, tmp, &s4fs_chan.queued, list) {
		list_del_init(&p->list);
		p->resp.err = EIO;
		p->resp.flags = 0;
		p->completed = true;
		complete(&p->done);
	}
	list_for_each_entry_safe(p, tmp, &s4fs_chan.inflight, list) {
		list_del_init(&p->list);
		p->resp.err = EIO;
		p->resp.flags = 0;
		p->completed = true;
		complete(&p->done);
	}
	spin_unlock_irqrestore(&s4fs_chan.lock, flags);
	wake_up_interruptible_all(&s4fs_chan.poll_wq);
	return 0;
}

static ssize_t s4fs_dev_read(struct file *file, char __user *buf, size_t count, loff_t *ppos)
{
	struct s4fs_pending *p;
	struct s4fs_req *copy;
	unsigned long flags;
	int ret;

	if (count < sizeof(*copy))
		return -EINVAL;

	ret = wait_event_interruptible(s4fs_chan.poll_wq, ({
		bool has_req;
		spin_lock_irqsave(&s4fs_chan.lock, flags);
		has_req = !list_empty(&s4fs_chan.queued) || !s4fs_chan.ready;
		spin_unlock_irqrestore(&s4fs_chan.lock, flags);
		has_req;
	}));
	if (ret)
		return ret;

	copy = kmalloc(sizeof(*copy), GFP_KERNEL);
	if (!copy)
		return -ENOMEM;

	spin_lock_irqsave(&s4fs_chan.lock, flags);
	if (!s4fs_chan.ready || list_empty(&s4fs_chan.queued)) {
		spin_unlock_irqrestore(&s4fs_chan.lock, flags);
		kfree(copy);
		return 0;
	}
	p = list_first_entry(&s4fs_chan.queued, struct s4fs_pending, list);
	list_move_tail(&p->list, &s4fs_chan.inflight);
	*copy = p->req;
	spin_unlock_irqrestore(&s4fs_chan.lock, flags);

	if (copy_to_user(buf, copy, sizeof(*copy))) {
		kfree(copy);
		return -EFAULT;
	}
	kfree(copy);
	return sizeof(*copy);
}

static ssize_t s4fs_dev_write(struct file *file, const char __user *buf, size_t count, loff_t *ppos)
{
	struct s4fs_resp *resp;
	struct s4fs_pending *p, *tmp;
	unsigned long flags;
	ssize_t ret = sizeof(*resp);

	if (count < sizeof(*resp))
		return -EINVAL;
	resp = kmalloc(sizeof(*resp), GFP_KERNEL);
	if (!resp)
		return -ENOMEM;
	if (copy_from_user(resp, buf, sizeof(*resp))) {
		kfree(resp);
		return -EFAULT;
	}

	spin_lock_irqsave(&s4fs_chan.lock, flags);
	if (!s4fs_chan.ready || resp->gen != s4fs_chan.gen) {
		spin_unlock_irqrestore(&s4fs_chan.lock, flags);
		kfree(resp);
		return -ESTALE;
	}
	list_for_each_entry_safe(p, tmp, &s4fs_chan.inflight, list) {
		if (p->req.id == resp->id) {
			list_del_init(&p->list);
			p->resp = *resp;
			p->completed = true;
			complete(&p->done);
			break;
		}
	}
	spin_unlock_irqrestore(&s4fs_chan.lock, flags);
	kfree(resp);
	return ret;
}

static const struct file_operations s4fs_dev_fops = {
	.owner   = THIS_MODULE,
	.open    = s4fs_dev_open,
	.release = s4fs_dev_release,
	.read    = s4fs_dev_read,
	.write   = s4fs_dev_write,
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

	req = kzalloc(sizeof(*req), GFP_KERNEL);
	resp = kmalloc(sizeof(*resp), GFP_KERNEL);
	if (!req || !resp) {
		kfree(req);
		kfree(resp);
		folio_unlock(folio);
		return -ENOMEM;
	}

	req->inode = inode->i_ino;
	req->offset = folio_pos(folio);
	req->op = S4FS_OP_READPAGE;
	req->size = min_t(u32, folio_size(folio), S4FS_MAX_PAGE_DATA);

	err = s4fs_submit(req, resp);
	if (err || !(resp->flags & S4FS_FLAG_CACHEABLE)) {
		kfree(req);
		kfree(resp);
		folio_unlock(folio);
		return err ? err : -EIO;
	}

	kaddr = kmap_local_folio(folio, 0);
	memset(kaddr, 0, folio_size(folio));
	memcpy(kaddr, resp->data, min_t(u32, resp->data_len, folio_size(folio)));
	kunmap_local(kaddr);
	kfree(req);
	kfree(resp);

	folio_mark_uptodate(folio);
	folio_unlock(folio);
	return 0;
}

static int s4fs_flush_folio(struct folio *folio)
{
	struct inode *inode = folio->mapping->host;
	struct s4fs_req *req;
	struct s4fs_resp *resp;
	void *kaddr;
	loff_t isize = i_size_read(inode);
	loff_t pos = folio_pos(folio);
	u32 len;
	int err;

	if (pos >= isize)
		return 0;
	len = min_t(u32, min_t(loff_t, isize - pos, folio_size(folio)), S4FS_MAX_PAGE_DATA);

	req = kzalloc(sizeof(*req), GFP_KERNEL);
	resp = kmalloc(sizeof(*resp), GFP_KERNEL);
	if (!req || !resp) {
		kfree(req);
		kfree(resp);
		return -ENOMEM;
	}

	req->inode = inode->i_ino;
	req->offset = pos;
	req->op = S4FS_OP_WRITEPAGE;
	req->size = len;

	kaddr = kmap_local_folio(folio, 0);
	memcpy(req->data, kaddr, len);
	kunmap_local(kaddr);

	err = s4fs_submit(req, resp);
	kfree(req);
	kfree(resp);
	return err;
}

static int s4fs_writepages(struct address_space *mapping, struct writeback_control *wbc)
{
	struct folio_batch fbatch;
	pgoff_t index = wbc->range_start >> PAGE_SHIFT;
	pgoff_t end = wbc->range_end >> PAGE_SHIFT;
	int err = 0;

	folio_batch_init(&fbatch);
	while (index <= end) {
		unsigned int nr, i;

		nr = filemap_get_folios_tag(mapping, &index, end, PAGECACHE_TAG_DIRTY, &fbatch);
		if (!nr)
			break;
		for (i = 0; i < nr; i++) {
			struct folio *folio = fbatch.folios[i];

			folio_lock(folio);
			if (folio_clear_dirty_for_io(folio)) {
				folio_start_writeback(folio);
				err = s4fs_flush_folio(folio);
				folio_end_writeback(folio);
				if (err)
					mapping_set_error(mapping, err);
			}
			folio_unlock(folio);
			if (err)
				break;
		}
		folio_batch_release(&fbatch);
		if (err)
			break;
	}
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

	req = kzalloc(sizeof(*req), GFP_KERNEL);
	resp = kmalloc(sizeof(*resp), GFP_KERNEL);
	if (!req || !resp) {
		kfree(req);
		kfree(resp);
		return -ENOMEM;
	}

	req->inode = inode->i_ino;
	req->op = S4FS_OP_FSYNC;
	err = s4fs_submit(req, resp);
	kfree(req);
	kfree(resp);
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
	.writepages  = s4fs_writepages,
	.write_begin = simple_write_begin,
	.write_end   = s4fs_write_end,
	.dirty_folio = filemap_dirty_folio,
};

static const struct file_operations s4fs_file_ops = {
	.llseek      = generic_file_llseek,
	.read_iter   = generic_file_read_iter,
	.write_iter  = generic_file_write_iter,
	.mmap        = generic_file_mmap,
	.fsync       = s4fs_fsync,
	.splice_read = filemap_splice_read,
};

static struct inode *s4fs_make_inode(struct super_block *sb, umode_t mode, u64 ino)
{
	struct inode *inode = new_inode(sb);

	if (!inode)
		return NULL;
	inode->i_ino = ino;
	inode_init_owner(&nop_mnt_idmap, inode, NULL, mode);
	inode->i_mapping->a_ops = &s4fs_aops;
	if (S_ISDIR(mode)) {
		inode->i_op = &simple_dir_inode_operations;
		inode->i_fop = &simple_dir_operations;
	} else {
		inode->i_fop = &s4fs_file_ops;
	}
	return inode;
}

static const struct super_operations s4fs_sops = {
	.statfs = simple_statfs,
};

static int s4fs_fill_super(struct super_block *sb, struct fs_context *fc)
{
	struct inode *root;

	sb->s_magic = S4FS_MAGIC;
	sb->s_op = &s4fs_sops;

	root = s4fs_make_inode(sb, S_IFDIR | 0755, S4FS_ROOT_INO);
	if (!root)
		return -ENOMEM;

	sb->s_root = d_make_root(root);
	return sb->s_root ? 0 : -ENOMEM;
}

static int s4fs_get_tree(struct fs_context *fc)
{
	return get_tree_nodev(fc, s4fs_fill_super);
}

static const struct fs_context_operations s4fs_context_ops = {
	.get_tree = s4fs_get_tree,
};

static int s4fs_init_fs_context(struct fs_context *fc)
{
	fc->ops = &s4fs_context_ops;
	return 0;
}

static struct file_system_type s4fs_fs_type = {
	.owner           = THIS_MODULE,
	.name            = "s4fs",
	.init_fs_context = s4fs_init_fs_context,
	.kill_sb         = kill_anon_super,
};

static int __init s4fs_init(void)
{
	int err;

	spin_lock_init(&s4fs_chan.lock);
	INIT_LIST_HEAD(&s4fs_chan.queued);
	INIT_LIST_HEAD(&s4fs_chan.inflight);
	init_waitqueue_head(&s4fs_chan.poll_wq);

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
MODULE_DESCRIPTION("Spacewave OS high-performance read/write page-cache UnixFS kernel filesystem");
