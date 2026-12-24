import { describe, expect, it } from 'vitest'
import {
  Client,
  createHandler,
  createMux,
  openRpcStream,
  type ServerContext,
} from 'starpc'
import { EchoerClient, EchoerDefinition } from 'starpc/echo'
import { protoBase64 } from '@aptre/protobuf-es-lite'

import { PluginCaller } from '../../plugin/plugin.pb.js'
import {
  parsePluginCallerComponentID,
  pluginCallerFromContext,
  servePluginRpc,
} from './plugin-caller.js'

// hostStamp is the component ID the Go host writes for the plugin notes, bound
// to space-a, in the host set.
const hostStamp = 'CgVub3RlcxIHc3BhY2UtYRgB'

// stamp encodes caller as the host does.
function stamp(caller: PluginCaller): string {
  return protoBase64
    .enc(PluginCaller.toBinary(caller))
    .replaceAll('+', '-')
    .replaceAll('/', '_')
    .replace(/=+$/, '')
}

const invalidStamps: [string, string][] = [
  ['an empty ID', ''],
  ['a plain plugin ID', 'spacewave-core'],
  ['text outside base64url', 'not a stamp!'],
  ['padded base64', `${stamp({ pluginId: 'notes' })}=`],
  ['a truncated group', 'A'],
  ['no plugin ID', stamp({ bindingKey: 'space-a' })],
  ['an invalid plugin ID', stamp({ pluginId: 'Not_Valid' })],
  ['a plugin ID that is too long', stamp({ pluginId: 'a'.repeat(64) })],
]

describe('parsePluginCallerComponentID', () => {
  it('decodes the ID the Go host writes', () => {
    expect(parsePluginCallerComponentID(hostStamp)).toMatchObject({
      pluginId: 'notes',
      bindingKey: 'space-a',
      hostSet: true,
    })
  })

  it.each(invalidStamps)('refuses %s', (_name, componentId) => {
    expect(() => parsePluginCallerComponentID(componentId)).toThrow(
      'plugin caller',
    )
  })
})

describe('servePluginRpc', () => {
  // connect serves an Echo that answers with the caller's plugin ID.
  const connect = (componentId: string) => {
    const mux = createMux()
    mux.register(
      createHandler(EchoerDefinition, {
        Echo: async (_request, _signal, context) => ({
          body: pluginCallerFromContext(context)?.pluginId,
        }),
      }),
    )
    return new EchoerClient(
      new Client(() =>
        openRpcStream(componentId, (request) =>
          servePluginRpc(request, mux.lookupMethod),
        ),
      ),
    )
  }

  it('carries the caller to the handler', async () => {
    await expect(connect(hostStamp).Echo({ body: 'who' })).resolves.toEqual({
      body: 'notes',
    })
  })

  it.each(invalidStamps)('serves nothing to %s', async (_name, componentId) => {
    await expect(connect(componentId).Echo({ body: 'who' })).rejects.toThrow()
  })

  it('finds no caller outside a PluginRpc call', () => {
    const context: ServerContext = { signal: new AbortController().signal }
    expect(pluginCallerFromContext(context)).toBeUndefined()
    expect(pluginCallerFromContext(undefined)).toBeUndefined()
  })
})
