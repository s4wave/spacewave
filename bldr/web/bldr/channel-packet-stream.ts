import { type ChannelStream, type PacketStream } from 'starpc'

// channelPacketStream supplies the PacketStream lifecycle contract while the
// ChannelStream remains responsible for transport teardown.
export function channelPacketStream(channel: ChannelStream): PacketStream {
  return {
    source: channel.source,
    sink: channel.sink,
    close: async () => channel.close(),
    abort: (error) => channel.close(error),
  }
}

// OwnedPacketStream is a ChannelStream that one runtime client generation
// holds. It calls release once, when the stream closes, aborts, or finishes in
// both directions. One finished direction is not enough, because a peer may
// still reply on the other.
export class OwnedPacketStream implements PacketStream {
  public readonly source: PacketStream['source']
  public readonly sink: PacketStream['sink']
  private sourceClosed = false
  private sinkClosed = false
  private released = false

  constructor(
    private readonly inner: ChannelStream,
    private readonly release: () => void,
  ) {
    this.source = this.wrapSource(inner.source)
    this.sink = async (source) => {
      try {
        await inner.sink(source)
      } finally {
        this.sinkClosed = true
        this.releaseIfBothDirectionsClosed()
      }
    }
  }

  public async close(): Promise<void> {
    this.releaseOnce()
    this.inner.close()
  }

  public abort(error: Error): void {
    this.releaseOnce()
    this.inner.close(error)
  }

  private async *wrapSource(
    source: PacketStream['source'],
  ): PacketStream['source'] {
    try {
      yield* source
    } finally {
      this.sourceClosed = true
      this.releaseIfBothDirectionsClosed()
    }
  }

  private releaseIfBothDirectionsClosed(): void {
    if (this.sourceClosed && this.sinkClosed) {
      this.releaseOnce()
    }
  }

  private releaseOnce(): void {
    if (this.released) {
      return
    }
    this.released = true
    this.release()
  }
}
