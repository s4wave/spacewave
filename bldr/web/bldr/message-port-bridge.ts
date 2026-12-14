// MessagePortBridgeCallback is called with a data packet.
export type MessagePortBridgeCallback<T> = (
  data: T,
  ports?: readonly MessagePortBridge<unknown>[],
) => void

// MessagePortBridge is a message port emulated with callback functions.
// Type parameters are <Incoming, Outgoing>
//
// This is a workaround for MessagePort not being transferable over ContextBridge.
// https://github.com/electron/electron/issues/27024#issuecomment-745553550
// https://github.com/electron/electron/issues/34905#issuecomment-1855161085
export interface MessagePortBridge<I, O = I> {
  // start sets the message callback function and starts messages.
  start: (cb: MessagePortBridgeCallback<O>) => void
  // write writes data to the remote.
  write: (data: I, ports?: readonly MessagePortBridge<unknown>[]) => void
  // close closes the port.
  close: () => void
}

// collectStandaloneBuffers gathers standalone ArrayBuffers for zero-copy
// MessagePort transfers inside the renderer without detaching shared views.
function collectStandaloneBuffers(
  value: unknown,
  out: Transferable[],
  seen: Set<ArrayBuffer>,
): void {
  if (!value || typeof value !== 'object') return
  if (value instanceof ArrayBuffer) {
    if (!seen.has(value)) {
      seen.add(value)
      out.push(value)
    }
    return
  }
  if (ArrayBuffer.isView(value)) {
    const buf = value.buffer
    if (
      buf instanceof ArrayBuffer &&
      value.byteOffset === 0 &&
      value.byteLength === buf.byteLength &&
      !seen.has(buf)
    ) {
      seen.add(buf)
      out.push(buf)
    }
    return
  }
  if (Array.isArray(value)) {
    for (const item of value) {
      collectStandaloneBuffers(item, out, seen)
    }
    return
  }
  for (const field of Object.values(value as Record<string, unknown>)) {
    if (field && typeof field === 'object') {
      collectStandaloneBuffers(field, out, seen)
    }
  }
}

// postWithTransfers transfers standalone ArrayBuffers alongside any MessagePorts.
function postWithTransfers(
  port: MessagePort,
  data: unknown,
  ports?: MessagePort[],
): void {
  const transfer: Transferable[] = ports ? [...ports] : []
  collectStandaloneBuffers(data, transfer, new Set())
  if (transfer.length > 0) {
    port.postMessage(data, transfer)
  } else {
    port.postMessage(data)
  }
}

// messagePortBridgeToMessagePort converts a MessagePortBridge into a MessagePort.
export function messagePortBridgeToMessagePort<T>(
  bridge: MessagePortBridge<T>,
): MessagePort {
  const channel = new MessageChannel()
  const localPort = channel.port1
  const bridgePort = channel.port2
  bridge.start((data: T, ports?: readonly MessagePortBridge<unknown>[]) => {
    if (ports && ports.length) {
      const bridgePorts = ports.map((port) =>
        messagePortBridgeToMessagePort(port),
      )
      postWithTransfers(bridgePort, data, bridgePorts)
    } else {
      postWithTransfers(bridgePort, data)
    }
  })
  bridgePort.onmessage = (ev) => {
    const { data, ports } = ev
    if (ports && ports.length) {
      const bridgePorts = ports.map((port) =>
        messagePortToMessagePortBridge(port),
      )
      bridge.write(data, bridgePorts)
    } else {
      bridge.write(data)
    }
  }
  bridgePort.start()
  return localPort
}

// messagePortToMessagePortBridge converts a MessagePort into a MessagePortBridge.
export function messagePortToMessagePortBridge<T>(
  port: MessagePort,
): MessagePortBridge<T> {
  return {
    start: (cb: MessagePortBridgeCallback<T>) => {
      port.onmessage = (ev) => {
        if (ev.ports && ev.ports.length) {
          const bridgePorts = ev.ports.map((port) =>
            messagePortToMessagePortBridge(port),
          )
          cb(ev.data, bridgePorts)
        } else {
          cb(ev.data)
        }
      }
      port.start()
    },
    write: (data: T, ports?: readonly MessagePortBridge<unknown>[]) => {
      if (ports && ports.length) {
        const bridgePorts = ports.map((port) =>
          messagePortBridgeToMessagePort(port),
        )
        postWithTransfers(port, data, bridgePorts)
      } else {
        postWithTransfers(port, data)
      }
    },
    close: () => {
      port.close()
    },
  }
}
