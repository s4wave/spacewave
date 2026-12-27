import type { ComponentProps } from 'react'

import { ViewerStatus } from '@s4wave/web/object/ViewerStatus.js'

import { UnixFSOfflineNote } from './UnixFSOfflineNote.js'
import { UnixFSBrowserShell } from './UnixFSBrowserShell.js'

type UnixFSBrowserShellProps = Omit<
  ComponentProps<typeof UnixFSBrowserShell>,
  'children'
>

type UnixFSBrowserUnavailableStateProps =
  | {
      kind: 'error'
      shellProps: UnixFSBrowserShellProps
      error: Error
      onRetry: () => void
    }
  | { kind: 'not-found' }

// UnixFSBrowserUnavailableState stands in for the file list when it cannot be
// read: a failed read keeps the path bar and offers Retry, and files that are
// gone say so alone.
export function UnixFSBrowserUnavailableState(
  props: UnixFSBrowserUnavailableStateProps,
) {
  if (props.kind === 'error') {
    return (
      <UnixFSBrowserShell {...props.shellProps}>
        <div className="bg-file-back min-h-0 flex-1 overflow-auto">
          <ViewerStatus
            state="failed"
            message={
              props.error.message
                ? `Couldn’t open this folder: ${props.error.message}`
                : 'Couldn’t open this folder.'
            }
            retry={props.onRetry}
          />
          <UnixFSOfflineNote />
        </div>
      </UnixFSBrowserShell>
    )
  }

  return (
    <div
      data-testid="unixfs-browser"
      className="bg-file-back h-full w-full overflow-auto"
    >
      <ViewerStatus
        state="failed"
        message="These files are missing. Someone may have deleted them."
      />
    </div>
  )
}
