import { describe, expect, it, vi } from 'vitest'

import { ErrorCode as RpcErrorCode } from '../../net/rpc/errcode/errcode.pb.js'

import { Engine } from './engine.js'
import type { ClientResourceRef } from '@aptre/bldr-sdk/resource/client.js'
import { ObjectState } from './object-state.js'
import {
  SetRootRefRequest,
  SetRootRefResponse,
  ExecuteWorldBatchRequest,
  ExecuteWorldBatchResponse,
} from './world.pb.js'
import { EngineWorldState } from './engine-state.js'
import {
  PluginOpTimeoutError,
  PluginUnavailableError,
  WorldBatchRefusal,
} from './errors.js'
import { WorldErrorCode, type WorldMutation } from './world.pb.js'

// fakeEngine answers each batch with the next response and fails any
// transaction, so a write that opens one fails the test.
function fakeEngine(...responses: ExecuteWorldBatchResponse[]) {
  const executeWorldBatch = vi.fn(async (_mutations: WorldMutation[]) => {
    return responses.shift() ?? { seqno: 1n }
  })
  const newTransaction = vi.fn(() => {
    throw new Error('opened a transaction')
  })
  const engine = { executeWorldBatch, newTransaction } as unknown as Engine
  return { engine, executeWorldBatch, newTransaction }
}

// The generated SRPC clients encode the writer's base and decode wire codes;
// this transport stub supplies bytes, not already-decoded response objects.
describe('prepared root wire replies', () => {
  it('preserves unary and batch Superseded as typed SDK refusals', async () => {
    const base = { bucketId: 'writer-read-base' }
    const unaryRequest = vi.fn(
      async (_service: string, method: string, data: Uint8Array) => {
        expect(method).toBe('SetRootRef')
        expect(
          SetRootRefRequest.fromBinary(data).expected_root_ref_presence,
        ).toEqual({
          case: 'expectedRootRef',
          value: base,
        })
        return SetRootRefResponse.toBinary({
          errorCodes: [RpcErrorCode.WORLD_SUPERSEDED as never],
          errorMessage: 'world candidate superseded',
        })
      },
    )
    const unary = new ObjectState({
      client: { request: unaryRequest },
    } as unknown as ClientResourceRef)
    await expect(unary.setRootRef({}, base)).rejects.toMatchObject({
      superseded: true,
    })
    expect(unaryRequest).toHaveBeenCalledOnce()

    const batchRequest = vi.fn(
      async (_service: string, _method: string, data: Uint8Array) => {
        const mutation =
          ExecuteWorldBatchRequest.fromBinary(data).mutations?.[0]?.mutation
        if (mutation?.case === 'createObject')
          return ExecuteWorldBatchResponse.toBinary({ seqno: 1n })
        expect(mutation).toMatchObject({
          case: 'setRootRef',
          value: {
            expected_root_ref_presence: {
              case: 'expectedRootRef',
              value: base,
            },
          },
        })
        return ExecuteWorldBatchResponse.toBinary({
          errorCodes: [RpcErrorCode.WORLD_SUPERSEDED as never],
          errorMessage: 'world candidate superseded',
          failedIndex: 0,
        })
      },
    )
    const engine = new Engine({
      client: { request: batchRequest },
    } as unknown as ClientResourceRef)
    const object = await new EngineWorldState(engine, true).createObject(
      'a',
      {},
    )
    await expect(object.setRootRef({}, base)).rejects.toMatchObject({
      superseded: true,
    })
    expect(batchRequest).toHaveBeenCalledTimes(2)
  })
})

describe('EngineWorldState writes', () => {
  it('sends each write as one batch and opens no transaction', async () => {
    const { engine, executeWorldBatch, newTransaction } = fakeEngine(
      { seqno: 7n },
      { seqno: 8n },
      { seqno: 9n },
      { seqno: 10n, results: [{ rev: 3n }] },
      { seqno: 11n, results: [{ rev: 4n }] },
      { seqno: 12n, results: [{ rev: 5n }] },
    )
    const ws = new EngineWorldState(engine, true)

    const obj = await ws.createObject('a', {})
    await ws.renameObject('a', 'b', { descendants: true })
    expect(await ws.applyWorldOp('op', new Uint8Array(), 'peer')).toEqual({
      seqno: 9n,
      sysErr: false,
    })
    expect(await obj.setRootRef({}, { bucketId: 'writer-read-base' })).toEqual({
      rev: 3n,
    })
    expect(await obj.applyObjectOp('op', new Uint8Array(), 'peer')).toEqual({
      rev: 4n,
    })
    expect(await obj.incrementRev()).toEqual({ rev: 5n })
    await ws.setGraphQuad('<a>', '<p>', '<b>')
    await ws.deleteGraphQuad('<a>', '<p>', '<b>')
    await ws.deleteGraphObject('a')

    const cases = executeWorldBatch.mock.calls.map(([mutations]) => {
      expect(mutations).toHaveLength(1)
      return mutations[0].mutation?.case
    })
    expect(cases).toEqual([
      'createObject',
      'renameObject',
      'op',
      'setRootRef',
      'applyObjectOp',
      'incrementRev',
      'setGraphQuad',
      'deleteGraphQuad',
      'deleteGraphObject',
    ])
    expect(executeWorldBatch.mock.calls[1][0][0].mutation?.value).toEqual({
      oldObjectKey: 'a',
      newObjectKey: 'b',
      descendants: true,
    })
    expect(executeWorldBatch.mock.calls[3][0][0].mutation?.value).toEqual({
      objectKey: 'a',
      rootRef: {},
      expected_root_ref_presence: {
        case: 'expectedRootRef',
        value: { bucketId: 'writer-read-base' },
      },
    })
    expect(newTransaction).not.toHaveBeenCalled()
  })

  it('reports an absent object to deleteObject as not deleted', async () => {
    const { engine } = fakeEngine(
      { seqno: 2n },
      { errorCode: WorldErrorCode.OBJECT_NOT_FOUND },
    )
    const ws = new EngineWorldState(engine, true)
    expect(await ws.deleteObject('a')).toEqual({ deleted: true })
    expect(await ws.deleteObject('a')).toEqual({ deleted: false })
  })

  it('deletes a batch in ascending key order with first-occurrence flags', async () => {
    const { engine, executeWorldBatch } = fakeEngine(
      { errorCode: WorldErrorCode.OBJECT_NOT_FOUND },
      { seqno: 2n },
      { seqno: 3n },
      { seqno: 4n },
      { seqno: 5n },
    )
    const ws = new EngineWorldState(engine, true)
    const keys = ['obj/c', 'missing/1', 'obj/a', 'obj/c', '\u{1F600}', '\uFFFF']
    expect(await ws.deleteObjects(keys)).toEqual({
      deleted: [true, false, true, false, true, true],
    })
    const order = executeWorldBatch.mock.calls.map(
      ([mutations]) =>
        (mutations[0].mutation?.value as { objectKey?: string } | undefined)
          ?.objectKey,
    )
    expect(order).toEqual([
      'missing/1',
      'obj/a',
      'obj/c',
      '\uFFFF',
      '\u{1F600}',
    ])
  })

  it('throws refusals as typed errors', async () => {
    const { engine } = fakeEngine(
      { seqno: 1n },
      { errorCode: WorldErrorCode.OBJECT_NOT_FOUND },
      { errorCode: WorldErrorCode.PLUGIN_OP_TIMEOUT },
      { errorCode: WorldErrorCode.PLUGIN_UNAVAILABLE },
    )
    const ws = new EngineWorldState(engine, true)
    const obj = await ws.createObject('a', {})
    await expect(obj.incrementRev()).rejects.toBeInstanceOf(WorldBatchRefusal)
    await expect(
      obj.applyObjectOp('op', new Uint8Array(), 'peer'),
    ).rejects.toBeInstanceOf(PluginOpTimeoutError)
    await expect(
      obj.applyObjectOp('op', new Uint8Array(), 'peer'),
    ).rejects.toBeInstanceOf(PluginUnavailableError)
  })

  it('throws when an applied object write carries no revision', async () => {
    const { engine } = fakeEngine(
      { seqno: 1n },
      { seqno: 2n },
      { seqno: 3n, results: [] },
      { seqno: 4n, results: [{}] },
    )
    const ws = new EngineWorldState(engine, true)
    const obj = await ws.createObject('a', {})
    await expect(obj.incrementRev()).rejects.toThrow()
    await expect(
      obj.setRootRef({}, { bucketId: 'writer-read-base' }),
    ).rejects.toThrow()
    await expect(
      obj.applyObjectOp('op', new Uint8Array(), 'peer'),
    ).rejects.toThrow()
  })

  it('refuses writes on a read-only state without a round trip', async () => {
    const { engine, executeWorldBatch } = fakeEngine()
    const ws = new EngineWorldState(engine, false)
    await expect(ws.createObject('a', {})).rejects.toThrow()
    expect(executeWorldBatch).not.toHaveBeenCalled()
  })
})
