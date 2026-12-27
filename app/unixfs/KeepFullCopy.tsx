import { useId } from 'react'
import { LuHardDriveDownload } from 'react-icons/lu'

import { useResourceValue } from '@aptre/bldr-sdk/hooks/useResource.js'
import type { Session } from '@s4wave/sdk/session/session.js'
import { useWatchSpacesList } from '@s4wave/app/system/useSystemStatus.js'
import { SessionContext } from '@s4wave/web/contexts/resource-contexts.js'
import { SpaceContainerContext } from '@s4wave/web/contexts/space-container-context.js'
import { ViewerNotice } from '@s4wave/web/object/ViewerNotice.js'
import { Button } from '@s4wave/web/ui/button.js'
import { cn } from '@s4wave/web/style/utils.js'

import {
  keepFullCopyApplies,
  keepFullCopyHint,
  shownKeepFullCopy,
  type KeepFullCopyAction,
  type KeepFullCopyState,
} from './keep-full-copy.js'
import { useKeepFullCopy } from './useKeepFullCopy.js'

// keepFullCopyDrawn names the drawn state, as KeepFullCopy.view.ts does, for
// tests and captures.
function keepFullCopyDrawn(s: KeepFullCopyState | null): string {
  if (!s) return 'loading'
  if (s.sw === 'saving') return s.target ? 'turning-on' : 'turning-off'
  if (s.sw === 'failed') return 'failed'
  return s.keep ? 'on' : 'off'
}

// KeepFullCopyView draws this Device's "Keep a full copy" switch as a
// ViewerNotice row, following KeepFullCopy.tla: the stored value at rest and
// after a failed write, the requested value with no press offered while the
// write saves, and Retry beside the switch after a failure. A null state
// draws the switch disabled while the stored setting loads. The row wraps
// below a narrow pane, so nothing scrolls sideways at 360px.
export function KeepFullCopyView({
  state,
  onPress,
}: {
  state: KeepFullCopyState | null
  onPress: (action: KeepFullCopyAction) => void
}) {
  const labelId = useId()
  const shown = state ? shownKeepFullCopy(state) : []
  const flip = shown.find((a) => a !== 'retry')
  const saving = state?.sw === 'saving'
  const failed = state?.sw === 'failed'
  const checked = state ? (saving ? state.target : state.keep) : false
  return (
    <ViewerNotice
      testId="keep-full-copy"
      role={failed ? 'alert' : undefined}
      tone={failed ? 'alert' : 'neutral'}
      icon={failed ? undefined : <LuHardDriveDownload />}
      actions={
        <>
          {shown.includes('retry') ? (
            <Button
              variant="outline"
              size="xs"
              data-testid="keep-full-copy-retry"
              onClick={() => onPress('retry')}
            >
              Retry
            </Button>
          ) : null}
          <button
            type="button"
            role="switch"
            aria-checked={checked}
            aria-labelledby={labelId}
            aria-busy={saving || undefined}
            data-testid="keep-full-copy-switch"
            data-action={flip}
            disabled={!flip}
            onClick={() => {
              if (flip) onPress(flip)
            }}
            className={cn(
              // A coarse pointer gets a 44px target that takes no room.
              'focus-ring relative inline-flex h-4 w-7 shrink-0 items-center rounded-full transition-colors before:absolute before:-inset-x-2 before:-inset-y-3.5 fine-pointer:before:hidden',
              checked ? 'bg-brand' : 'bg-foreground/20',
              flip ? 'cursor-pointer' : 'cursor-not-allowed opacity-60',
            )}
          >
            <span
              aria-hidden
              className={cn(
                'bg-background size-3 rounded-full shadow transition-transform',
                checked ? 'translate-x-3.5' : 'translate-x-0.5',
              )}
            />
          </button>
        </>
      }
    >
      <span
        data-state={keepFullCopyDrawn(state)}
        className="flex flex-col gap-0.5"
      >
        <span id={labelId} className="font-medium">
          Keep a full copy
        </span>
        <span
          data-testid="keep-full-copy-hint"
          aria-live="polite"
          className="text-foreground-alt"
        >
          {state ? keepFullCopyHint(state) : 'Checking this Device'}
        </span>
      </span>
    </ViewerNotice>
  )
}

// KeepFullCopySwitch draws this Device's switch from the session's watched
// setting and writes each press through it.
export function KeepFullCopySwitch() {
  const session = useResourceValue(SessionContext.useContext()) as
    | Session
    | undefined
  const { state, press } = useKeepFullCopy(session)
  return <KeepFullCopyView state={state} onPress={press} />
}

// DriveKeepFullCopy draws this Device's switch under a linked folder's
// Drive when the switch changes what this Device copies of the Space: the
// session's local account replicates the Space and this Device does not
// link the folder.
export function DriveKeepFullCopy({
  providerId,
  linker,
}: {
  providerId: string
  linker: boolean
}) {
  const spaceId = SpaceContainerContext.useContextSafe()?.spaceId ?? ''
  const spaces = useWatchSpacesList()
  const source = spaceId
    ? spaces?.find(
        (space) => space.entry?.ref?.providerResourceRef?.id === spaceId,
      )?.entry?.source
    : undefined
  if (!keepFullCopyApplies({ providerId, linker, source })) return null
  return <KeepFullCopySwitch />
}
