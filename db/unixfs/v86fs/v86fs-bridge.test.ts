import assert from 'node:assert/strict'
import { describe, it, mock } from 'node:test'
import { pushable } from 'it-pushable'

import type { V86fsMessage } from './v86fs.pb.js'
import { createV86fsBridge } from './v86fs-bridge.js'

// newTestBridge returns a bridge whose server sends what the test pushes to
// responses.
function newTestBridge() {
  const responses = pushable<V86fsMessage>({ objectMode: true })
  const bridge = createV86fsBridge({ RelayV86fs: () => responses })
  return { bridge, responses }
}

describe('v86fs bridge', () => {
  for (const [name, err] of [
    ['ends', undefined],
    ['fails', new Error('connection lost')],
  ] as const) {
    it(`answers every request with an error once the stream ${name}`, async () => {
      const { bridge, responses } = newTestBridge()
      const getStatus = () =>
        new Promise<number>((resolve) => bridge.adapter.onClose(7, resolve))

      const waiting = getStatus()
      responses.end(err)
      assert.equal(await waiting, 5)
      assert.equal(await getStatus(), 5)
    })
  }

  it('holds server notifications until a notifier attaches', async () => {
    const { bridge, responses } = newTestBridge()
    const closed = new Promise<number>((resolve) =>
      bridge.adapter.onClose(7, resolve),
    )

    // The reply arrives after the notifications, so they are held by then.
    responses.push({
      body: {
        case: 'mountNotify',
        value: { name: 'home', mountPath: '/home' },
      },
    })
    responses.push({ body: { case: 'invalidateDir', value: { dirId: 9n } } })
    responses.push({ tag: 1, body: { case: 'closeReply', value: {} } })
    assert.equal(await closed, 0)

    const notifier = {
      invalidate_inode_range: mock.fn(),
      invalidate_dir: mock.fn(),
      mount_notify: mock.fn(),
      umount_notify: mock.fn(),
    }
    bridge.attachNotifier(notifier)
    assert.deepEqual(notifier.mount_notify.mock.calls[0]?.arguments, [
      'home',
      '/home',
    ])
    assert.deepEqual(notifier.invalidate_dir.mock.calls[0]?.arguments, [9])
    bridge.close()
  })
})
