import type { ClientResourceRef } from '@aptre/bldr-sdk/resource/client.js'
import { Resource } from '@aptre/bldr-sdk/resource/resource.js'
import type { TerminalFrame } from '@s4wave/sdk/terminal/terminal.pb.js'
import type { CDPFrame } from '../../os/guestbridge/guestbridge.pb.js'
import type { MessageStream } from 'starpc'

import { SandboxResourceServiceClient } from './sandbox_srpc.pb.js'

export { SandboxTypeID, SetSandboxStateOpTypeID } from './sandbox_typeid.pb.js'

/** SandboxHandle opens on-demand interactive attachments for one Sandbox. */
export class SandboxHandle extends Resource {
  private readonly service: SandboxResourceServiceClient

  constructor(resourceRef: ClientResourceRef) {
    super(resourceRef)
    this.service = new SandboxResourceServiceClient(resourceRef.client)
  }

  /** connectTerminal opens an on-demand interactive PTY stream to the running sandbox. */
  public connectTerminal(
    frames: MessageStream<TerminalFrame>,
    abortSignal?: AbortSignal,
  ): MessageStream<TerminalFrame> {
    return this.service.ConnectTerminal(frames, abortSignal)
  }

  /** tunnelCDP opens a bidirectional Chromium DevTools Protocol stream to the running sandbox. */
  public tunnelCDP(
    frames: MessageStream<CDPFrame>,
    abortSignal?: AbortSignal,
  ): MessageStream<CDPFrame> {
    return this.service.TunnelCDP(frames, abortSignal)
  }
}
