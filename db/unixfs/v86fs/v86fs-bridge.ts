/**
 * v86fs-bridge.ts: V86FSAdapter backed by v86fs SRPC client.
 *
 * The module bridges the v86 VirtioV86FS adapter callback interface to a
 * remote v86fs SRPC server over a bidirectional stream. Each adapter callback
 * sends a tagged request and resolves the reply callback when the
 * matching tagged response arrives. Untagged server notifications wait for
 * a notifier (the guest device) and are then delivered in order.
 *
 * The v86 plugin uses the bridge in a browser worker, and the forge boot script
 * uses it in Bun over a unix socket.
 */

import { pushable } from 'it-pushable'
import type { V86fsMessage as V86fsMessageType } from './v86fs.pb.js'
import { V86fsServiceClient } from './v86fs_srpc.pb.js'
import type { ProtoRpc } from 'starpc'

// ReplyHandler receives the full V86fsMessage and extracts what it needs.
type ReplyHandler = (msg: V86fsMessageType) => void

// streamEndedReply answers a request that the server cannot, with EIO.
const streamEndedReply: V86fsMessageType = {
  tag: 0,
  body: { case: 'errorReply', value: { status: 5 } },
}

// V86fsNotifier pushes host notifications into the guest. The v86
// VirtioV86FS device implements it.
export interface V86fsNotifier {
  invalidate_inode_range(inode_id: number, offset: number, size: number): void
  invalidate_dir(inode_id: number): void
  mount_notify(name: string, mount_path: string): void
  umount_notify(mount_path: string): void
}

// deliverV86fsNotification forwards one untagged server message.
function deliverV86fsNotification(
  notifier: V86fsNotifier,
  msg: V86fsMessageType,
): void {
  const body = msg.body
  switch (body?.case) {
    case 'invalidate':
      notifier.invalidate_inode_range(
        Number(body.value.inodeId ?? 0n),
        Number(body.value.offset ?? 0n),
        Number(body.value.size ?? 0n),
      )
      break
    case 'invalidateDir':
      notifier.invalidate_dir(Number(body.value.dirId ?? 0n))
      break
    case 'mountNotify':
      notifier.mount_notify(body.value.name ?? '', body.value.mountPath ?? '')
      break
    case 'umountNotify':
      notifier.umount_notify(body.value.mountPath ?? '')
      break
  }
}

export interface V86fsAdapter {
  onClose(handle_id: number, reply: (status: number) => void): void
  onGetattr(
    inode_id: number,
    reply: (
      status: number,
      mode: number,
      size: number,
      mtime_sec: number,
      mtime_nsec: number,
    ) => void,
  ): void
  onMount(
    name: string,
    reply: (status: number, root_inode_id: number, mode: number) => void,
  ): void
  onLookup(
    parent_id: number,
    name: string,
    reply: (
      status: number,
      inode_id: number,
      mode: number,
      size: number,
    ) => void,
  ): void
  onOpen(
    inode_id: number,
    flags: number,
    reply: (status: number, handle_id: number) => void,
  ): void
  onRead(
    handle_id: number,
    offset: number,
    size: number,
    reply: (status: number, data: Uint8Array) => void,
  ): void
}

// V86fsRelayClient opens the message stream to a v86fs server.
export type V86fsRelayClient = Pick<V86fsServiceClient, 'RelayV86fs'>

// V86fsBridge connects a guest's v86fs device to a v86fs server.
export interface V86fsBridge {
  // adapter is the virtio_v86fs_adapter option of the V86 constructor.
  adapter: V86fsAdapter & Record<string, unknown>
  // attachNotifier delivers the notifications held so far, then each new one.
  // The bridge holds them all until the first call.
  attachNotifier(notifier: V86fsNotifier): void
  // close ends the stream to the server.
  close(): void
  [Symbol.dispose](): void
}

/**
 * createV86fsSrpcAdapter creates a bridge to the v86fs server behind rpc.
 *
 * @param rpc: SRPC ProtoRpc connection to the v86fs server.
 * @param serviceOpts: Optional service routing options
 * (e.g. { service: 'prefix/...' }).
 */
export function createV86fsSrpcAdapter(
  rpc: ProtoRpc,
  serviceOpts?: { service: string },
): V86fsBridge {
  return createV86fsBridge(new V86fsServiceClient(rpc, serviceOpts))
}

/**
 * createV86fsBridge creates a bridge over client.
 *
 * The adapter forwards each callback as a tagged request and passes the tagged
 * response to its reply. Once the stream ends, for any reason, every callback
 * without a response gets EIO, and so does each later one. A guest whose
 * request gets no reply would wait forever.
 */
export function createV86fsBridge(client: V86fsRelayClient): V86fsBridge {
  const outgoing = pushable<V86fsMessageType>({ objectMode: true })
  const pending = new Map<number, ReplyHandler>()
  let nextTag = 1
  let ended = false
  let notifier: V86fsNotifier | undefined
  const heldNotifications: V86fsMessageType[] = []

  // Open the bidirectional SRPC stream.
  const responses = client.RelayV86fs(outgoing)

  // Dispatch each response by its tag. Notifications have no tag.
  async function readResponses(): Promise<void> {
    for await (const msg of responses) {
      const tag = msg.tag ?? 0
      if (tag === 0) {
        if (notifier) {
          deliverV86fsNotification(notifier, msg)
        } else {
          heldNotifications.push(msg)
        }
        continue
      }
      const handler = pending.get(tag)
      if (handler) {
        pending.delete(tag)
        handler(msg)
      }
    }
  }

  // Answer the callbacks that the ended stream leaves without a response.
  function endPending(): void {
    ended = true
    const handlers = [...pending.values()]
    pending.clear()
    for (const handler of handlers) {
      handler(streamEndedReply)
    }
  }
  void readResponses().then(endPending, endPending)

  function send(body: V86fsMessageType['body'], handler: ReplyHandler): void {
    if (ended) {
      handler(streamEndedReply)
      return
    }
    const tag = nextTag++
    pending.set(tag, handler)
    outgoing.push({ tag, body })
  }

  const adapter: V86fsBridge['adapter'] = {
    onMount(
      name: string,
      reply: (status: number, root_inode_id: number, mode: number) => void,
    ): void {
      send({ case: 'mountRequest', value: { name } }, (msg) => {
        if (msg.body?.case === 'errorReply') {
          reply(msg.body.value.status ?? 5, 0, 0)
          return
        }
        const r = msg.body?.case === 'mountReply' ? msg.body.value : undefined
        reply(r?.status ?? 0, Number(r?.rootInodeId ?? 0n), r?.mode ?? 0)
      })
    },

    onLookup(
      parent_id: number,
      name: string,
      reply: (
        status: number,
        inode_id: number,
        mode: number,
        size: number,
      ) => void,
    ): void {
      send(
        {
          case: 'lookupRequest',
          value: { parentId: BigInt(parent_id), name },
        },
        (msg) => {
          if (msg.body?.case === 'errorReply') {
            reply(msg.body.value.status ?? 5, 0, 0, 0)
            return
          }
          const r =
            msg.body?.case === 'lookupReply' ? msg.body.value : undefined
          reply(
            r?.status ?? 0,
            Number(r?.inodeId ?? 0n),
            r?.mode ?? 0,
            Number(r?.size ?? 0n),
          )
        },
      )
    },

    onGetattr(
      inode_id: number,
      reply: (
        status: number,
        mode: number,
        size: number,
        mtime_sec: number,
        mtime_nsec: number,
      ) => void,
    ): void {
      send(
        { case: 'getattrRequest', value: { inodeId: BigInt(inode_id) } },
        (msg) => {
          if (msg.body?.case === 'errorReply') {
            reply(msg.body.value.status ?? 5, 0, 0, 0, 0)
            return
          }
          const r =
            msg.body?.case === 'getattrReply' ? msg.body.value : undefined
          reply(
            r?.status ?? 0,
            r?.mode ?? 0,
            Number(r?.size ?? 0n),
            Number(r?.mtimeSec ?? 0n),
            r?.mtimeNsec ?? 0,
          )
        },
      )
    },

    onReaddir(
      dir_id: number,
      reply: (
        status: number,
        entries: Array<{ inode_id: number; dt_type: number; name: string }>,
      ) => void,
    ): void {
      send(
        { case: 'readdirRequest', value: { dirId: BigInt(dir_id) } },
        (msg) => {
          if (msg.body?.case === 'errorReply') {
            reply(msg.body.value.status ?? 5, [])
            return
          }
          const r =
            msg.body?.case === 'readdirReply' ? msg.body.value : undefined
          const entries = (r?.entries ?? []).map(
            (e: { inodeId?: bigint; dtType?: number; name?: string }) => ({
              inode_id: Number(e.inodeId ?? 0n),
              dt_type: e.dtType ?? 0,
              name: e.name ?? '',
            }),
          )
          reply(r?.status ?? 0, entries)
        },
      )
    },

    onOpen(
      inode_id: number,
      flags: number,
      reply: (status: number, handle_id: number) => void,
    ): void {
      send(
        {
          case: 'openRequest',
          value: { inodeId: BigInt(inode_id), flags },
        },
        (msg) => {
          if (msg.body?.case === 'errorReply') {
            reply(msg.body.value.status ?? 5, 0)
            return
          }
          const r = msg.body?.case === 'openReply' ? msg.body.value : undefined
          reply(r?.status ?? 0, Number(r?.handleId ?? 0n))
        },
      )
    },

    onClose(handle_id: number, reply: (status: number) => void): void {
      send(
        { case: 'closeRequest', value: { handleId: BigInt(handle_id) } },
        (msg) => {
          if (msg.body?.case === 'errorReply') {
            reply(msg.body.value.status ?? 5)
            return
          }
          const r = msg.body?.case === 'closeReply' ? msg.body.value : undefined
          reply(r?.status ?? 0)
        },
      )
    },

    onRead(
      handle_id: number,
      offset: number,
      size: number,
      reply: (status: number, data: Uint8Array) => void,
    ): void {
      send(
        {
          case: 'readRequest',
          value: {
            handleId: BigInt(handle_id),
            offset: BigInt(offset),
            size,
          },
        },
        (msg) => {
          if (msg.body?.case === 'errorReply') {
            reply(msg.body.value.status ?? 5, new Uint8Array(0))
            return
          }
          const r = msg.body?.case === 'readReply' ? msg.body.value : undefined
          reply(r?.status ?? 0, r?.data ?? new Uint8Array(0))
        },
      )
    },

    onCreate(
      parent_id: number,
      name: string,
      mode: number,
      reply: (status: number, inode_id: number, mode: number) => void,
    ): void {
      send(
        {
          case: 'createRequest',
          value: { parentId: BigInt(parent_id), name, mode },
        },
        (msg) => {
          if (msg.body?.case === 'errorReply') {
            reply(msg.body.value.status ?? 5, 0, 0)
            return
          }
          const r =
            msg.body?.case === 'createReply' ? msg.body.value : undefined
          reply(r?.status ?? 0, Number(r?.inodeId ?? 0n), r?.mode ?? 0)
        },
      )
    },

    onWrite(
      inode_id: number,
      offset: number,
      data: Uint8Array,
      reply: (status: number, bytes_written: number) => void,
    ): void {
      send(
        {
          case: 'writeRequest',
          value: { inodeId: BigInt(inode_id), offset: BigInt(offset), data },
        },
        (msg) => {
          if (msg.body?.case === 'errorReply') {
            reply(msg.body.value.status ?? 5, 0)
            return
          }
          const r = msg.body?.case === 'writeReply' ? msg.body.value : undefined
          reply(r?.status ?? 0, r?.bytesWritten ?? 0)
        },
      )
    },

    onMkdir(
      parent_id: number,
      name: string,
      mode: number,
      reply: (status: number, inode_id: number, mode: number) => void,
    ): void {
      send(
        {
          case: 'mkdirRequest',
          value: { parentId: BigInt(parent_id), name, mode },
        },
        (msg) => {
          if (msg.body?.case === 'errorReply') {
            reply(msg.body.value.status ?? 5, 0, 0)
            return
          }
          const r = msg.body?.case === 'mkdirReply' ? msg.body.value : undefined
          reply(r?.status ?? 0, Number(r?.inodeId ?? 0n), r?.mode ?? 0)
        },
      )
    },

    onSetattr(
      inode_id: number,
      valid: number,
      mode: number,
      size: number,
      reply: (status: number) => void,
    ): void {
      send(
        {
          case: 'setattrRequest',
          value: {
            inodeId: BigInt(inode_id),
            valid,
            mode,
            size: BigInt(size),
          },
        },
        (msg) => {
          if (msg.body?.case === 'errorReply') {
            reply(msg.body.value.status ?? 5)
            return
          }
          const r =
            msg.body?.case === 'setattrReply' ? msg.body.value : undefined
          reply(r?.status ?? 0)
        },
      )
    },

    onFsync(inode_id: number, reply: (status: number) => void): void {
      send(
        { case: 'fsyncRequest', value: { inodeId: BigInt(inode_id) } },
        (msg) => {
          if (msg.body?.case === 'errorReply') {
            reply(msg.body.value.status ?? 5)
            return
          }
          const r = msg.body?.case === 'fsyncReply' ? msg.body.value : undefined
          reply(r?.status ?? 0)
        },
      )
    },

    onUnlink(
      parent_id: number,
      name: string,
      reply: (status: number) => void,
    ): void {
      send(
        {
          case: 'unlinkRequest',
          value: { parentId: BigInt(parent_id), name },
        },
        (msg) => {
          if (msg.body?.case === 'errorReply') {
            reply(msg.body.value.status ?? 5)
            return
          }
          const r =
            msg.body?.case === 'unlinkReply' ? msg.body.value : undefined
          reply(r?.status ?? 0)
        },
      )
    },

    onRename(
      old_parent_id: number,
      old_name: string,
      new_parent_id: number,
      new_name: string,
      reply: (status: number) => void,
    ): void {
      send(
        {
          case: 'renameRequest',
          value: {
            oldParentId: BigInt(old_parent_id),
            oldName: old_name,
            newParentId: BigInt(new_parent_id),
            newName: new_name,
          },
        },
        (msg) => {
          if (msg.body?.case === 'errorReply') {
            reply(msg.body.value.status ?? 5)
            return
          }
          const r =
            msg.body?.case === 'renameReply' ? msg.body.value : undefined
          reply(r?.status ?? 0)
        },
      )
    },

    onSymlink(
      parent_id: number,
      name: string,
      target: string,
      reply: (status: number, inode_id: number, mode: number) => void,
    ): void {
      send(
        {
          case: 'symlinkRequest',
          value: { parentId: BigInt(parent_id), name, target },
        },
        (msg) => {
          if (msg.body?.case === 'errorReply') {
            reply(msg.body.value.status ?? 5, 0, 0)
            return
          }
          const r =
            msg.body?.case === 'symlinkReply' ? msg.body.value : undefined
          reply(r?.status ?? 0, Number(r?.inodeId ?? 0n), r?.mode ?? 0)
        },
      )
    },

    onReadlink(
      inode_id: number,
      reply: (status: number, target: string) => void,
    ): void {
      send(
        { case: 'readlinkRequest', value: { inodeId: BigInt(inode_id) } },
        (msg) => {
          if (msg.body?.case === 'errorReply') {
            reply(msg.body.value.status ?? 5, '')
            return
          }
          const r =
            msg.body?.case === 'readlinkReply' ? msg.body.value : undefined
          reply(r?.status ?? 0, r?.target ?? '')
        },
      )
    },

    onStatfs(
      reply: (
        status: number,
        blocks: number,
        bfree: number,
        bavail: number,
        files: number,
        ffree: number,
        bsize: number,
      ) => void,
    ): void {
      send({ case: 'statfsRequest', value: {} }, (msg) => {
        if (msg.body?.case === 'errorReply') {
          reply(msg.body.value.status ?? 5, 0, 0, 0, 0, 0, 0)
          return
        }
        const r = msg.body?.case === 'statfsReply' ? msg.body.value : undefined
        reply(
          r?.status ?? 0,
          Number(r?.blocks ?? 0n),
          Number(r?.bfree ?? 0n),
          Number(r?.bavail ?? 0n),
          Number(r?.files ?? 0n),
          Number(r?.ffree ?? 0n),
          r?.bsize ?? 4096,
        )
      })
    },
  }

  return {
    adapter,
    attachNotifier(next: V86fsNotifier) {
      notifier = next
      for (const msg of heldNotifications.splice(0)) {
        deliverV86fsNotification(next, msg)
      }
    },
    close() {
      outgoing.end()
    },
    [Symbol.dispose]() {
      this.close()
    },
  }
}
