import { MessageChannelMain, MessagePortMain } from 'electron'

// isMessageObject reports whether data is a non-null object payload.
function isMessageObject(data: unknown): data is Record<string, unknown> {
  return typeof data === 'object' && data !== null
}

// collectTransferableBuffers extracts standalone ArrayBuffers from a freshly
// deserialized MessagePortMain event so forwarding into a Node MessagePort
// inside Electron main avoids an extra structured-clone copy.
function collectTransferableBuffers(
  value: unknown,
  out: Transferable[],
  seen: Set<ArrayBuffer>,
): void {
  // Ignore primitives and nulls.
  if (!value || typeof value !== 'object') {
    return
  }

  // Transfer standalone ArrayBuffers and full-buffer typed-array views once.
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

  // Recurse into arrays and plain object fields.
  if (Array.isArray(value)) {
    for (const item of value) {
      collectTransferableBuffers(item, out, seen)
    }
    return
  }
  for (const field of Object.values(value as Record<string, unknown>)) {
    if (field && typeof field === 'object') {
      collectTransferableBuffers(field, out, seen)
    }
  }
}

// postToMainPort posts data into a Node MessagePort inside Electron main,
// transferring standalone ArrayBuffers alongside any converted MessagePorts.
// Never use this on a MessagePortMain: Electron's MessagePortMain only accepts
// MessagePortMain instances in its transfer list and delivers null otherwise.
function postToMainPort(
  target: MessagePort,
  data: unknown,
  ports: MessagePort[],
): void {
  const transfer: Transferable[] = [...ports]
  collectTransferableBuffers(data, transfer, new Set())
  if (transfer.length > 0) {
    target.postMessage(data, transfer)
  } else {
    target.postMessage(data)
  }
}

// postToPortMain posts data over a MessagePortMain without transferring
// ArrayBuffers; only converted MessagePortMain instances are transferred.
function postToPortMain(
  target: MessagePortMain,
  data: unknown,
  ports?: MessagePortMain[],
): void {
  if (ports && ports.length) {
    target.postMessage(data, ports)
  } else {
    target.postMessage(data)
  }
}

// closePorts closes any attached ports on a rejected message.
function closePorts(ports?: readonly { close: () => void }[]): void {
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

// abortPortPair logs a non-object message protocol error, notifies both peers
// with a ChannelStream/WebRuntimeClient teardown envelope, and closes both
// ends so RPCs fail loudly instead of hanging.
function abortPortPair(
  direction: string,
  data: unknown,
  mainPort: MessagePort,
  portMain: MessagePortMain,
  extraPorts?: readonly { close: () => void }[],
): void {
  // Close any attached ports and detach listeners from both ends.
  closePorts(extraPorts)
  mainPort.onmessage = null
  portMain.removeAllListeners('message')

  // Log the malformed payload and construct a teardown envelope for peers.
  const receivedType = data === null ? 'null' : typeof data
  const err = new Error(
    `electron ipc: received non-object message (${direction}, got ${receivedType})`,
  )
  console.error(err.message)
  const teardown = {
    from: 'electron-ipc',
    close: true,
    closed: true,
    teardown: true,
    error: err,
  }

  // Deliver the teardown envelope to both peers before closing both ports.
  try {
    mainPort.postMessage(teardown)
  } catch {
    // Ignore teardown post errors when the Node MessagePort is already closed.
  }
  try {
    portMain.postMessage(teardown)
  } catch {
    // Ignore teardown post errors when the MessagePortMain is already closed.
  }
  try {
    mainPort.close()
  } catch {
    // Ignore close errors on already-closed ports.
  }
  try {
    portMain.close()
  } catch {
    // Ignore close errors on already-closed ports.
  }
}

// messagePortToMessagePortMain converts a main-process Node MessagePort to a
// MessagePortMain.
export function messagePortToMessagePortMain(
  port: MessagePort,
): MessagePortMain {
  // Create a MessageChannelMain paired with the main-process Node MessagePort.
  const channel = new MessageChannelMain()
  let closed = false

  // Forward messages from MessagePortMain into the Node MessagePort.
  channel.port1.on('message', (ev) => {
    if (closed) {
      closePorts(ev.ports)
      return
    }
    if (!isMessageObject(ev.data)) {
      closed = true
      abortPortPair(
        'portMain->mainPort',
        ev.data,
        port,
        channel.port1,
        ev.ports,
      )
      return
    }
    const ports =
      ev.ports && ev.ports.length
        ? ev.ports.map((p) => messagePortMainToMessagePort(p))
        : []
    postToMainPort(port, ev.data, ports)
  })

  // Forward messages from the Node MessagePort into MessagePortMain.
  port.onmessage = (ev) => {
    if (closed) {
      closePorts(ev.ports)
      return
    }
    if (!isMessageObject(ev.data)) {
      closed = true
      abortPortPair(
        'mainPort->portMain',
        ev.data,
        port,
        channel.port1,
        ev.ports,
      )
      return
    }
    const ports =
      ev.ports && ev.ports.length
        ? ev.ports.map((p) => messagePortToMessagePortMain(p))
        : undefined
    postToPortMain(channel.port1, ev.data, ports)
  }

  // Start both ports and return the peer MessagePortMain.
  port.start()
  channel.port1.start()
  return channel.port2
}

// messagePortMainToMessagePort converts a MessagePortMain to a main-process
// Node MessagePort.
export function messagePortMainToMessagePort(
  portMain: MessagePortMain,
): MessagePort {
  // Create a Node MessageChannel paired with the incoming MessagePortMain.
  const channel = new MessageChannel()
  let closed = false

  // Forward messages from the Node MessagePort into MessagePortMain.
  channel.port1.onmessage = (ev) => {
    if (closed) {
      closePorts(ev.ports)
      return
    }
    if (!isMessageObject(ev.data)) {
      closed = true
      abortPortPair(
        'mainPort->portMain',
        ev.data,
        channel.port1,
        portMain,
        ev.ports,
      )
      return
    }
    const ports =
      ev.ports && ev.ports.length
        ? ev.ports.map((p) => messagePortToMessagePortMain(p))
        : undefined
    postToPortMain(portMain, ev.data, ports)
  }

  // Forward messages from MessagePortMain into the Node MessagePort.
  portMain.on('message', (ev) => {
    if (closed) {
      closePorts(ev.ports)
      return
    }
    if (!isMessageObject(ev.data)) {
      closed = true
      abortPortPair(
        'portMain->mainPort',
        ev.data,
        channel.port1,
        portMain,
        ev.ports,
      )
      return
    }
    const ports =
      ev.ports && ev.ports.length
        ? ev.ports.map((p) => messagePortMainToMessagePort(p))
        : []
    postToMainPort(channel.port1, ev.data, ports)
  })

  // Start both ports and return the peer Node MessagePort.
  portMain.start()
  channel.port1.start()
  return channel.port2
}
