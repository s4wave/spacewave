import { MessageChannelMain, MessagePortMain } from 'electron'

// collectTransferableBuffers extracts standalone ArrayBuffers so renderer-bound
// MessagePort transfers move frame payloads zero-copy instead of structured-cloning.
function collectTransferableBuffers(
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

// postToRendererPort transfers standalone ArrayBuffers alongside any MessagePorts.
function postToRendererPort(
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

// messagePortToMessagePortMain converts a renderer MessagePort to a MessagePortMain.
export function messagePortToMessagePortMain(
  port: MessagePort,
): MessagePortMain {
  const channel = new MessageChannelMain()
  channel.port1.on('message', (ev) => {
    const ports =
      ev.ports && ev.ports.length
        ? ev.ports.map((p) => messagePortMainToMessagePort(p))
        : []
    postToRendererPort(port, ev.data, ports)
  })
  port.onmessage = (ev) => {
    if (ev.ports && ev.ports.length) {
      const ports = ev.ports.map((port) => messagePortToMessagePortMain(port))
      channel.port1.postMessage(ev.data, ports)
    } else {
      channel.port1.postMessage(ev.data)
    }
  }
  port.start()
  channel.port1.start()
  return channel.port2
}

// messagePortMainToMessagePort converts a MessagePortMain to a renderer MessagePort.
export function messagePortMainToMessagePort(
  portMain: MessagePortMain,
): MessagePort {
  const channel = new MessageChannel()
  channel.port1.onmessage = (ev) => {
    if (ev.ports && ev.ports.length) {
      const ports = ev.ports.map((port) => messagePortToMessagePortMain(port))
      portMain.postMessage(ev.data, ports)
    } else {
      portMain.postMessage(ev.data)
    }
  }
  portMain.on('message', (ev) => {
    const ports =
      ev.ports && ev.ports.length
        ? ev.ports.map((p) => messagePortMainToMessagePort(p))
        : []
    postToRendererPort(channel.port1, ev.data, ports)
  })
  portMain.start()
  channel.port1.start()
  return channel.port2
}
