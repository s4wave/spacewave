import type { Resource } from '@aptre/bldr-sdk/hooks/useResource.js'
import type { TerminalHandle } from '@s4wave/sdk/terminal/terminal.js'
import type { Terminal } from '@s4wave/sdk/terminal/terminal.pb.js'

import type { TerminalViewState } from './TerminalView.js'
import { terminalOpenFailure, terminalStatusFailure } from './terminal-copy.js'

// terminalViewState derives what the viewer draws, as TerminalViewer.tla
// models the view. The body shows the handle's status until the handle opens.
// The watch reports its parent's failure as its own, so the watch is read only
// on an open handle, where the watch's failure is a notice above the screen
// with its own Retry.
// The screen's connection draws its own card inside TerminalPane.
export function terminalViewState(
  handle: Resource<TerminalHandle>,
  watch: Resource<Terminal | undefined>,
): TerminalViewState {
  if (handle.error) {
    return {
      body: 'status',
      status: {
        state: 'failed',
        message: terminalOpenFailure(handle.error.message),
        retry: handle.retry,
      },
    }
  }
  if (!handle.value) {
    return {
      body: 'status',
      status: { state: 'waiting', what: 'the terminal', rows: 0 },
    }
  }
  if (watch.error) {
    return {
      body: 'screen',
      notice: {
        state: 'failed',
        message: terminalStatusFailure(watch.error.message),
        retry: watch.retry,
      },
    }
  }
  return { body: 'screen', session: watch.value ?? undefined }
}
