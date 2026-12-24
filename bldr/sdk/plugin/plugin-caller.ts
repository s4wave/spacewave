import {
  createContextKey,
  handleRpcStream,
  Server,
  serverContextValue,
  withServerContextValue,
  type LookupMethod,
  type MessageStream,
  type RpcStreamPacket,
  type ServerContext,
} from 'starpc'
import { protoBase64 } from '@aptre/protobuf-es-lite'

import { PluginCaller } from '../../plugin/plugin.pb.js'

// maxPluginIdLength is the longest plugin ID the host accepts.
const maxPluginIdLength = 63

// pluginIdPattern matches a plugin ID, which is a DNS label.
const pluginIdPattern = /^[a-z0-9]([-a-z0-9]*[a-z0-9])?$/

const pluginCallerKey = createContextKey<PluginCaller>()

/**
 * parsePluginCallerComponentID decodes a PluginRpc component ID into the caller
 * the host stamped on it. It throws for an ID that does not decode or names no
 * valid plugin. The Go counterpart is in bldr/plugin/plugin-caller.go.
 */
export function parsePluginCallerComponentID(
  componentId: string,
): PluginCaller {
  // Decode the message, which the host writes in unpadded base64url.
  let caller: PluginCaller
  try {
    if (!/^[-\w]*$/.test(componentId)) throw new Error('invalid base64url')
    caller = PluginCaller.fromBinary(protoBase64.dec(componentId))
  } catch (cause) {
    throw new Error('decode plugin caller', { cause })
  }

  // Require a valid caller plugin ID.
  const pluginId = caller.pluginId ?? ''
  if (pluginId.length > maxPluginIdLength || !pluginIdPattern.test(pluginId)) {
    throw new Error('plugin caller: invalid plugin id')
  }
  return caller
}

/** withPluginCaller returns a context carrying caller. */
export function withPluginCaller(
  context: ServerContext,
  caller: PluginCaller,
): ServerContext {
  return withServerContextValue(context, pluginCallerKey, caller)
}

/**
 * pluginCallerFromContext returns the plugin that made the call, or undefined
 * for a call that did not arrive through servePluginRpc.
 */
export function pluginCallerFromContext(
  context: ServerContext | undefined,
): PluginCaller | undefined {
  return context && serverContextValue(context, pluginCallerKey)
}

/**
 * servePluginRpc serves a PluginRpc stream with the services lookupMethod
 * finds. Every call it serves carries the caller the host stamped on the
 * stream. It refuses a stream whose component ID is not a host-stamped caller.
 */
export function servePluginRpc(
  request: MessageStream<RpcStreamPacket>,
  lookupMethod: LookupMethod,
): MessageStream<RpcStreamPacket> {
  return handleRpcStream(
    request[Symbol.asyncIterator](),
    async (componentId) => {
      const caller = parsePluginCallerComponentID(componentId)
      return new Server(async (serviceID, methodID) => {
        const invoke = await lookupMethod(serviceID, methodID)
        if (!invoke) return null
        return (source, sink, context) =>
          invoke(source, sink, withPluginCaller(context, caller))
      }).rpcStreamHandler
    },
  )
}
