import { describe, it, expect, vi } from 'vitest'

import { Resource } from '@aptre/bldr-sdk/resource/resource.js'
import type { ClientResourceRef } from '@aptre/bldr-sdk/resource/client.js'

import {
  ExecuteQuickstartRequest,
  ExecuteQuickstartResponse,
  ListQuickstartsResponse,
  QuickstartRegistration,
  RegisterQuickstartRequest,
  RegisterQuickstartResponse,
  SeedQuickstartRequest,
  SeedQuickstartResponse,
  WatchQuickstartsResponse,
} from './registry.pb.js'
import { QuickstartRegistry } from './registry.js'
import {
  executeQuickstart,
  seedErrorResponse,
  throwQuickstartError,
} from './quickstart-error.js'
import {
  DurabilityUnknownError,
  PluginOpTimeoutError,
  PluginUnavailableError,
  WorldBatchRefusal,
  WorldCommitError,
} from '../../world/errors.js'
import { KNOWN_ERROR_CODE } from '../../world/known-error-code.js'
import { WorldErrorCode } from '../../world/world.pb.js'

function createMockRef(): ClientResourceRef {
  return {
    resourceId: 42,
    released: false,
    client: {},
    createRef: () => createMockRef(),
    createResource: () => null,
    release: () => {},
    [Symbol.dispose]: () => {},
  } as unknown as ClientResourceRef
}

describe('QuickstartRegistry proto types', () => {
  it('QuickstartRegistration carries plugin-owned app metadata', () => {
    const reg = QuickstartRegistration.create({
      quickstartId: 'gizmo-workspace',
      registrationId: 7,
      pluginId: 'gizmo-web',
      name: 'Gizmo Workspace',
      description: 'Operator workspace',
      category: 'tools',
      iconName: 'bot',
      spaceName: 'Gizmo Workspace',
      requiredPluginIds: ['gizmo-core', 'gizmo-web'],
    })
    expect(reg.quickstartId).toBe('gizmo-workspace')
    expect(reg.registrationId).toBe(7)
    expect(reg.pluginId).toBe('gizmo-web')
    expect(reg.name).toBe('Gizmo Workspace')
    expect(reg.requiredPluginIds).toEqual(['gizmo-core', 'gizmo-web'])
  })

  it('RegisterQuickstartRequest has registration metadata', () => {
    const req = RegisterQuickstartRequest.create({
      registration: {
        quickstartId: 'gizmo-workspace',
        pluginId: 'gizmo-web',
        name: 'Gizmo Workspace',
        description: 'Operator workspace',
        category: 'tools',
      },
    })
    expect(req.registration?.quickstartId).toBe('gizmo-workspace')
    expect(req.registration?.pluginId).toBe('gizmo-web')
  })

  it('RegisterQuickstartResponse has resourceId', () => {
    const resp = RegisterQuickstartResponse.create({ resourceId: 99 })
    expect(resp.resourceId).toBe(99)
  })

  it('execution messages carry resource ids and routing hints', () => {
    const executeReq = ExecuteQuickstartRequest.create({
      quickstartId: 'gizmo-workspace',
      spaceResourceId: 42,
    })
    const executeResp = ExecuteQuickstartResponse.create({
      indexPath: 'gizmo/operator-home',
      pluginIds: ['gizmo-core', 'gizmo-web'],
    })
    const seedReq = SeedQuickstartRequest.create({
      quickstartId: 'gizmo-workspace',
      attachedEngineResourceId: 77,
    })
    const seedResp = SeedQuickstartResponse.create({
      indexPath: 'gizmo/operator-home',
      pluginIds: ['gizmo-web'],
    })
    expect(executeReq.spaceResourceId).toBe(42)
    expect(executeResp.pluginIds).toEqual(['gizmo-core', 'gizmo-web'])
    expect(seedReq.attachedEngineResourceId).toBe(77)
    expect(seedResp.indexPath).toBe('gizmo/operator-home')
  })

  it('ListQuickstartsResponse and WatchQuickstartsResponse carry registrations', () => {
    const registrations = [
      { quickstartId: 'alpha', registrationId: 1, pluginId: 'plugin-a' },
      { quickstartId: 'zeta', registrationId: 2, pluginId: 'plugin-b' },
    ]
    const list = ListQuickstartsResponse.create({ registrations })
    const watch = WatchQuickstartsResponse.create({ registrations })
    expect(list.registrations).toHaveLength(2)
    expect(watch.registrations?.[1].pluginId).toBe('plugin-b')
  })

  it('QuickstartRegistration round-trips through binary serialization', () => {
    const original = QuickstartRegistration.create({
      quickstartId: 'gizmo-workspace',
      registrationId: 42,
      pluginId: 'gizmo-web',
      name: 'Gizmo Workspace',
      description: 'Operator workspace',
      category: 'tools',
      requiredPluginIds: ['gizmo-core', 'gizmo-web'],
    })
    const bytes = QuickstartRegistration.toBinary(original)
    const decoded = QuickstartRegistration.fromBinary(bytes)
    expect(decoded.quickstartId).toBe('gizmo-workspace')
    expect(decoded.registrationId).toBe(42)
    expect(decoded.requiredPluginIds).toEqual(['gizmo-core', 'gizmo-web'])
  })
})

describe('QuickstartRegistry SDK class', () => {
  it('constructs with mock ClientResourceRef', () => {
    const ref = createMockRef()
    const registry = new QuickstartRegistry(ref)
    expect(registry).toBeDefined()
    expect(registry.id).toBe(42)
  })

  it('extends Resource base class', () => {
    const ref = createMockRef()
    const registry = new QuickstartRegistry(ref)
    expect(registry).toBeInstanceOf(Resource)
  })

  it('has registerQuickstart method', () => {
    const ref = createMockRef()
    const registry = new QuickstartRegistry(ref)
    expect(typeof registry.registerQuickstart).toBe('function')
  })

  it('has listQuickstarts method', () => {
    const ref = createMockRef()
    const registry = new QuickstartRegistry(ref)
    expect(typeof registry.listQuickstarts).toBe('function')
  })

  it('has watchQuickstarts method', () => {
    const ref = createMockRef()
    const registry = new QuickstartRegistry(ref)
    expect(typeof registry.watchQuickstarts).toBe('function')
  })

  it('has executeQuickstart method', () => {
    const ref = createMockRef()
    const registry = new QuickstartRegistry(ref)
    expect(typeof registry.executeQuickstart).toBe('function')
  })
})

describe('Quickstart error class', () => {
  it('throws the typed error a response carries', () => {
    expect(() =>
      throwQuickstartError({
        errorCode: WorldErrorCode.PLUGIN_OP_TIMEOUT,
        errorMessage: 'seed took too long',
      }),
    ).toThrow(PluginOpTimeoutError)
    expect(() =>
      throwQuickstartError({ errorCode: WorldErrorCode.PLUGIN_UNAVAILABLE }),
    ).toThrow(PluginUnavailableError)
    expect(() =>
      throwQuickstartError({ errorCode: WorldErrorCode.ROOT_NOT_HELD }),
    ).toThrow(WorldCommitError)
  })

  it('keeps the server message beside the typed error', () => {
    let thrown: unknown
    try {
      throwQuickstartError({
        errorCode: WorldErrorCode.PLUGIN_OP_TIMEOUT,
        errorMessage: 'seed took too long',
      })
    } catch (err) {
      thrown = err
    }
    expect(thrown).toBeInstanceOf(PluginOpTimeoutError)
    expect(((thrown as Error).cause as Error).message).toBe(
      'seed took too long',
    )
  })

  it('returns for a response with no error code', () => {
    expect(() => throwQuickstartError({})).not.toThrow()
    expect(() =>
      throwQuickstartError({ errorCode: WorldErrorCode.UNSPECIFIED }),
    ).not.toThrow()
  })

  it('throws a plain Error for a code this build does not decode', () => {
    let thrown: unknown
    try {
      throwQuickstartError({
        errorCode: KNOWN_ERROR_CODE + 50,
        errorMessage: 'a newer failure',
      })
    } catch (err) {
      thrown = err
    }
    expect((thrown as Error).constructor).toBe(Error)
    expect((thrown as Error).message).toBe('a newer failure')
  })

  it('executeQuickstart sends knownErrorCode and throws the typed error', async () => {
    const ExecuteQuickstart = vi.fn().mockResolvedValue({
      errorCode: WorldErrorCode.PLUGIN_OP_TIMEOUT,
      errorMessage: 'timed out',
    })
    await expect(
      executeQuickstart(
        { ExecuteQuickstart },
        {
          quickstartId: 'q',
          spaceResourceId: 3,
        },
      ),
    ).rejects.toBeInstanceOf(PluginOpTimeoutError)
    expect(ExecuteQuickstart).toHaveBeenCalledWith(
      {
        quickstartId: 'q',
        spaceResourceId: 3,
        knownErrorCode: KNOWN_ERROR_CODE,
      },
      undefined,
    )
  })

  it('executeQuickstart returns an older response with no error code', async () => {
    const response = { indexPath: 'a/b', pluginIds: ['p'] }
    const ExecuteQuickstart = vi.fn().mockResolvedValue(response)
    await expect(
      executeQuickstart({ ExecuteQuickstart }, { quickstartId: 'q' }),
    ).resolves.toBe(response)
  })

  it('executeQuickstart passes a plain RPC error through as Error(message)', async () => {
    const ExecuteQuickstart = vi
      .fn()
      .mockRejectedValue(new Error('seed quickstart: old failure'))
    const err: unknown = await executeQuickstart(
      { ExecuteQuickstart },
      { quickstartId: 'q' },
    ).catch((e: unknown) => e)
    expect((err as Error).constructor).toBe(Error)
    expect((err as Error).message).toBe('seed quickstart: old failure')
  })

  describe('seedErrorResponse', () => {
    const request = { quickstartId: 'q', knownErrorCode: KNOWN_ERROR_CODE }

    it('classifies a timeout and a refusal differently', () => {
      expect(
        seedErrorResponse(request, new PluginOpTimeoutError()).errorCode,
      ).toBe(WorldErrorCode.PLUGIN_OP_TIMEOUT)
      expect(
        seedErrorResponse(
          request,
          new WorldBatchRefusal(0, WorldErrorCode.OBJECT_NOT_FOUND),
        ).errorCode,
      ).toBe(WorldErrorCode.OBJECT_NOT_FOUND)
      expect(
        seedErrorResponse(
          request,
          new WorldCommitError(WorldErrorCode.ROOT_NOT_HELD, 'refused'),
        ).errorMessage,
      ).toBe('refused')
    })

    it('rethrows an error with no class', () => {
      const err = new Error('plain')
      expect(() => seedErrorResponse(request, err)).toThrow(err)
    })

    it('rethrows an unknown durability outcome, which no code may carry', () => {
      expect(() =>
        seedErrorResponse(request, new DurabilityUnknownError()),
      ).toThrow(DurabilityUnknownError)
    })

    it('rethrows to a registry that decodes no code', () => {
      expect(() =>
        seedErrorResponse({ quickstartId: 'q' }, new PluginOpTimeoutError()),
      ).toThrow(PluginOpTimeoutError)
    })
  })
})
