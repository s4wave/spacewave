import { pipe } from 'it-pipe'
import type { HandleStreamCtr, PacketStream } from 'starpc'

import { messagePortPacketStream } from '../entrypoint/browser/message-port-packet-stream.js'

// AcceptedPluginStreams serves the streams that callers open to a Go plugin,
// for one run of the plugin. Each stream crosses to Go over a MessagePort.
export class AcceptedPluginStreams {
  private readonly active = new Set<PacketStream>()
  private terminalError?: Error

  constructor(private readonly handleStreamCtr: HandleStreamCtr) {}

  // ended reports whether the plugin's run ended.
  public get ended(): boolean {
    return this.terminalError !== undefined
  }

  // setAccept passes the plugin's end of each new stream to acceptStream. With
  // no acceptStream, callers wait until the plugin accepts streams again.
  public setAccept(acceptStream?: (localPort: MessagePort) => void): void {
    if (this.terminalError) return
    this.handleStreamCtr.set(
      acceptStream && ((channel) => this.serve(channel, acceptStream)),
    )
  }

  // end closes every active stream and fails each later one with err, because
  // the plugin's run ended.
  public end(err: Error): void {
    this.terminalError = err
    this.handleStreamCtr.set(async () => {
      throw err
    })
    for (const stream of this.active) {
      void stream.close()
    }
    this.active.clear()
  }

  private async serve(
    channel: PacketStream,
    acceptStream: (localPort: MessagePort) => void,
  ): Promise<void> {
    if (this.terminalError) {
      throw this.terminalError
    }

    const { port1, port2 } = new MessageChannel()
    try {
      acceptStream(port1)
    } catch (err) {
      port1.close()
      port2.close()
      throw err
    }

    // The Go reader ends only on the null write EOF, so close through the
    // stream, which sends it before it releases the port.
    const stream = messagePortPacketStream(port2)
    this.active.add(stream)
    try {
      await pipe(channel, stream, channel)
    } finally {
      this.active.delete(stream)
      void stream.close()
    }
  }
}
