// SPDX-License-Identifier: GPL-2.0
/*
 * s4fs.c - Read-only page-cache-backed Linux kernel filesystem for Spacewave OS.
 *
 * Implements the kernel side of db/unixfs/s4fs/S4FSProtocol.tla:
 *   - Concurrent multi-request queue over /dev/s4fs (no single-channel stall).
 *   - Session generation counter bumped on every reconnect (stale replies ignored).
 *   - Disconnect draining: closing /dev/s4fs immediately wakes every pending
 *     kernel waiter with -EIO so a userspace crash never deadlocks a reader.
 *   - Immutable pages filled directly into the Linux page cache only on ErrOK
 *     with S4FS_FLAG_CACHEABLE set.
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

static void s4fs_drain_pending_locked(void)
{
	struct s4fs_pending *p, *tmp;

	list_for_each_entry_safe(p, tmp, &s4fs_chan.queued, list) {
		list_del_init(&p->list);
		p->resp.err = -EIO;
		p->resp.flags = 0;
		p->completed = true;
		complete(&p->done);
	}
	list_for_each_entry_safe(p, tmp, &s4fs_chan.inflight, list) {
		list_del_init(&p->list);
		p->resp.err = -EIO;
		p->resp.flags = 0;
		p->completed = true;
		complete(&p->done);
	}
}

static int s4fs_submit(struct s4fs_req *req, struct s4fs_resp *resp)
{
	struct s4fs_pending *p;
	unsigned long flags;

	p = kzalloc(sizeof(*p), GFP_KERNEL);
	if (!p)
		return -ENOMEM;

	init_completion(&p->done);
	INIT_LIST_HEAD(&p->list);
	p->req = *req;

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
	wait_for_completion(&p->done);

	*resp = p->resp;
	kfree(p);
	return resp->err < 0 ? resp->err : (resp->err > 0 ? -resp->err : 0);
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
	unsigned long flags;

	spin_lock_irqsave(&s4fs_chan.lock, flags);
	s4fs_chan.ready = false;
	s4fs_drain_pending_locked();
	spin_unlock_irqrestore(&s4fs_chan.lock, flags);
	return 0;
}

static ssize_t s4fs_dev_read(struct file *file, char __user *buf, size_t count, loff_t *ppos)
{
	struct s4fs_pending *p = NULL;
	struct s4fs_req copy;
	unsigned long flags;
	int ret;

	if (count < sizeof(copy))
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

	spin_lock_irqsave(&s4fs_chan.lock, flags);
	if (!s4fs_chan.ready || list_empty(&s4fs_chan.queued)) {
		spin_unlock_irqrestore(&s4fs_chan.lock, flags);
		return 0;
	}
	p = list_first_entry(&s4fs_chan.queued, struct s4fs_pending, list);
	list_move_tail(&p->list, &s4fs_chan.inflight);
	copy = p->req;
	spin_unlock_irqrestore(&s4fs_chan.lock, flags);

	if (copy_to_user(buf, &copy, sizeof(copy)))
		return -EFAULT;
	return sizeof(copy);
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
	struct s4fs_req req = {
		.inode  = inode->i_ino,
		.offset = folio_pos(folio),
		.op     = S4FS_OP_READPAGE,
		.size   = min_t(u32, folio_size(folio), S4FS_MAX_PAGE_DATA),
	};
	struct s4fs_resp *resp;
	void *kaddr;
	int err;

	resp = kmalloc(sizeof(*resp), GFP_KERNEL);
	if (!resp) {
		folio_unlock(folio);
		return -ENOMEM;
	}

	err = s4fs_submit(&req, resp);
	if (err || !(resp->flags & S4FS_FLAG_CACHEABLE)) {
		kfree(resp);
		folio_unlock(folio);
		return err ? err : -EIO;
	}

	kaddr = kmap_local_folio(folio, 0);
	memset(kaddr, 0, folio_size(folio));
	memcpy(kaddr, resp->data, min_t(u32, resp->data_len, folio_size(folio)));
	kunmap_local(kaddr);
	kfree(resp);

	folio_mark_uptodate(folio);
	folio_unlock(folio);
	return 0;
}

static const struct address_space_operations s4fs_aops = {
	.read_folio = s4fs_read_folio,
};

static const struct super_operations s4fs_sops = {
	.statfs = simple_statfs,
};

static int s4fs_fill_super(struct super_block *sb, struct fs_context *fc)
{
	struct inode *root;

	sb->s_magic = S4FS_MAGIC;
	sb->s_op = &s4fs_sops;
	sb->s_flags |= SB_RDONLY;

	root = new_inode(sb);
	if (!root)
		return -ENOMEM;

	root->i_ino = S4FS_ROOT_INO;
	inode_init_owner(&nop_mnt_idmap, root, NULL, S_IFDIR | 0555);
	root->i_op = &simple_dir_inode_operations;
	root->i_fop = &simple_dir_operations;
	root->i_mapping->a_ops = &s4fs_aops;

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
MODULE_DESCRIPTION("Spacewave OS read-only page-cache-backed UnixFS kernel filesystem");
