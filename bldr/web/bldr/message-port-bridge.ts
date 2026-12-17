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

// isMessageObject reports whether data is a non-null object payload.
function isMessageObject(data: unknown): data is Record<string, unknown> {
  return typeof data === 'object' && data !== null
}

// buildProtocolTeardown logs a malformed bridge payload and returns a teardown
// envelope understood by ChannelStream and WebRuntimeClientInstance.
function buildProtocolTeardown(
  direction: string,
  data: unknown,
): Record<string, unknown> {
  const receivedType = data === null ? 'null' : typeof data
  const err = new Error(
    `message-port-bridge: received non-object message (${direction}, got ${receivedType})`,
  )
  console.error(err.message)
  return {
    from: 'message-port-bridge',
    close: true,
    closed: true,
    teardown: true,
    error: err,
  }
}

// closeMessagePorts closes any attached MessagePorts on a failed message.
function closeMessagePorts(ports?: readonly MessagePort[]): void {
  if (!ports) {
    return
  }
  for (const port of ports) {
    try {
      port.close()
    } catch {
      // Ignore close errors on already-closed ports.
    }
  }
}

// closeBridgePorts closes any attached MessagePortBridges on a failed message.
function closeBridgePorts(ports?: readonly MessagePortBridge<unknown>[]): void {
  if (!ports) {
    return
  }
  for (const port of ports) {
    try {
      port.close()
    } catch {
      // Ignore close errors on already-closed bridges.
    }
  }
}

// postMessagePort sends data over port without transferring ArrayBuffers.
// Electron MessagePortMain cannot deserialize transferred ArrayBuffers and
// delivers ev.data === null; only nested MessagePorts belong in the transfer
// list.
function postMessagePort(
  port: MessagePort,
  data: unknown,
  ports?: MessagePort[],
): void {
  if (ports && ports.length) {
    port.postMessage(data, ports)
  } else {
    port.postMessage(data)
  }
}

// messagePortBridgeToMessagePort converts a MessagePortBridge into a MessagePort.
export function messagePortBridgeToMessagePort<T>(
  bridge: MessagePortBridge<T>,
): MessagePort {
  // Allocate a MessageChannel whose port2 forwards between the bridge and port1.
  const channel = new MessageChannel()
  const localPort = channel.port1
  const bridgePort = channel.port2
  let closed = false

  // abortBridge tears down both ends after a malformed payload.
  const abortBridge = (
    direction: string,
    data: unknown,
    notifyPort: boolean,
    notifyBridge: boolean,
  ) => {
    // Guard against duplicate teardowns and detach message handlers.
    if (closed) {
      return
    }
    closed = true
    bridgePort.onmessage = null

    // Notify both sides with a teardown envelope before closing their ports.
    const teardown = buildProtocolTeardown(direction, data)
    if (notifyPort) {
      try {
        bridgePort.postMessage(teardown)
      } catch {
        // Ignore teardown post errors when the port is already closed.
      }
    }
    if (notifyBridge) {
      try {
        bridge.write(teardown as T)
      } catch {
        // Ignore teardown write errors when the bridge is already closed.
      }
    }
    try {
      bridgePort.close()
    } catch {
      // Ignore close errors on already-closed ports.
    }
    try {
      bridge.close()
    } catch {
      // Ignore close errors on already-closed bridges.
    }
  }

  // Forward bridge messages onto the MessagePort without transferring buffers.
  bridge.start((data: T, ports?: readonly MessagePortBridge<unknown>[]) => {
    if (closed) {
      closeBridgePorts(ports)
      return
    }
    if (!isMessageObject(data)) {
      closeBridgePorts(ports)
      abortBridge('bridge->port', data, true, true)
      return
    }
    if (ports && ports.length) {
      const bridgePorts = ports.map((port) =>
        messagePortBridgeToMessagePort(port),
      )
      postMessagePort(bridgePort, data, bridgePorts)
    } else {
      postMessagePort(bridgePort, data)
    }
  })

  // Forward incoming MessagePort messages back across the bridge.
  bridgePort.onmessage = (ev) => {
    const { data, ports } = ev
    if (closed) {
      closeMessagePorts(ports)
      return
    }
    if (!isMessageObject(data)) {
      closeMessagePorts(ports)
      abortBridge('port->bridge', data, true, true)
      return
    }
    if (ports && ports.length) {
      const bridgePorts = ports.map((port) =>
        messagePortToMessagePortBridge(port),
      )
      bridge.write(data as T, bridgePorts)
    } else {
      bridge.write(data as T)
    }
  }

  // Start message delivery on bridgePort and return the peer port.
  bridgePort.start()
  return localPort
}

// messagePortToMessagePortBridge converts a MessagePort into a MessagePortBridge.
export function messagePortToMessagePortBridge<T>(
  port: MessagePort,
): MessagePortBridge<T> {
  // Track closure state and the active bridge callback for protocol teardown.
  let closed = false
  let onMessageCb: MessagePortBridgeCallback<T> | undefined

  // abortPort tears down the wrapped port after a malformed payload.
  const abortPort = (
    direction: string,
    data: unknown,
    notifyLocal: boolean,
    notifyRemote: boolean,
  ) => {
    // Guard against duplicate teardowns and detach the port handler.
    if (closed) {
      return
    }
    closed = true
    port.onmessage = null

    // Notify both sides with a teardown envelope before closing the port.
    const teardown = buildProtocolTeardown(direction, data)
    if (notifyLocal && onMessageCb) {
      try {
        onMessageCb(teardown as T)
      } catch {
        // Ignore callback errors during protocol teardown.
      }
    }
    if (notifyRemote) {
      try {
        port.postMessage(teardown)
      } catch {
        // Ignore post errors when the port is already closed.
      }
    }
    try {
      port.close()
    } catch {
      // Ignore close errors on already-closed ports.
    }
  }

  // Return the callback-based bridge adapter over port.
  return {
    start: (cb: MessagePortBridgeCallback<T>) => {
      onMessageCb = cb
      port.onmessage = (ev) => {
        if (closed) {
          closeMessagePorts(ev.ports)
          return
        }
        if (!isMessageObject(ev.data)) {
          closeMessagePorts(ev.ports)
          abortPort('port->callback', ev.data, true, true)
          return
        }
        if (ev.ports && ev.ports.length) {
          const bridgePorts = ev.ports.map((p) =>
            messagePortToMessagePortBridge(p),
          )
          cb(ev.data as T, bridgePorts)
        } else {
          cb(ev.data as T)
        }
      }
      port.start()
    },
    write: (data: T, ports?: readonly MessagePortBridge<unknown>[]) => {
      if (closed) {
        closeBridgePorts(ports)
        return
      }
      if (!isMessageObject(data)) {
        closeBridgePorts(ports)
        abortPort('write->port', data, true, true)
        return
      }
      if (ports && ports.length) {
        const bridgePorts = ports.map((p) => messagePortBridgeToMessagePort(p))
        postMessagePort(port, data, bridgePorts)
      } else {
        postMessagePort(port, data)
      }
    },
    close: () => {
      closed = true
      port.onmessage = null
      port.close()
    },
  }
}
