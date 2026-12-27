import { useCallback, useState } from 'react'
import { LuFolderSync, LuHardDrive, LuLoader } from 'react-icons/lu'

import {
  useResourceValue,
  type Resource,
} from '@aptre/bldr-sdk/hooks/useResource.js'
import type { IWorldState } from '@s4wave/sdk/world/world-state.js'
import { SpaceContext } from '@s4wave/web/contexts/resource-contexts.js'
import { ViewerNotice } from '@s4wave/web/object/ViewerNotice.js'
import { Button } from '@s4wave/web/ui/button.js'
import { toast } from '@s4wave/web/ui/toaster.js'

import {
  linkedFolderNotice,
  pathShowsLink,
  type LinkedFolderNotice as Notice,
} from './linked-folder-status.js'
import { DriveKeepFullCopy } from './KeepFullCopy.js'
import { useLinkedFolder } from './useLinkedFolder.js'

// LinkedFolderNoticeView draws one linked-folder notice as a ViewerNotice
// row: its words, the counts or holders after them, and Reset where the
// linking Device must record the folder's new disk. The row wraps below a
// narrow pane, so nothing scrolls sideways at 360px.
export function LinkedFolderNoticeView({
  notice,
  onReset,
  resetting = false,
}: {
  notice: Notice
  onReset?: () => void
  resetting?: boolean
}) {
  return (
    <ViewerNotice
      testId="linked-folder-notice"
      role={notice.role}
      tone={notice.tone}
      icon={noticeIcon(notice)}
      actions={
        notice.reset && onReset ? (
          <Button
            variant="outline"
            size="xs"
            data-testid="linked-folder-reset"
            disabled={resetting}
            onClick={onReset}
          >
            {resetting ? 'Resetting' : 'Reset'}
          </Button>
        ) : undefined
      }
    >
      <span data-state={notice.state} className="flex flex-col gap-0.5">
        <span className="font-medium">{notice.text}</span>
        {notice.detail ? (
          <span
            data-testid="linked-folder-detail"
            className="text-foreground-alt tabular-nums"
          >
            {notice.detail}
          </span>
        ) : null}
        {notice.holders?.length ? (
          <span
            data-testid="linked-folder-holders"
            className="text-foreground-alt"
          >
            Held by {notice.holders.join(' and ')}
          </span>
        ) : null}
      </span>
    </ViewerNotice>
  )
}

// noticeIcon marks indexing with a spinner, a member's view of the owner's
// Device with a drive, and the rest with the tone's default or a sync mark.
function noticeIcon(notice: Notice) {
  if (notice.state === 'linker-indexing') {
    return <LuLoader className="motion-safe:animate-spin" />
  }
  if (notice.state.startsWith('member-')) return <LuHardDrive />
  if (notice.tone === 'neutral' || notice.tone === 'brand') {
    return <LuFolderSync />
  }
  return undefined
}

// DriveLinkedFolderNotice draws the linked folder's notice above a Drive
// whose current path shows the folder, from the linked folder's live state,
// and below it this Device's "Keep a full copy" switch where it applies.
export function DriveLinkedFolderNotice({
  worldState,
  driveKey,
  currentPath,
}: {
  worldState: Resource<IWorldState>
  driveKey: string
  currentPath: string
}) {
  const linked = useLinkedFolder(worldState, driveKey)
  const space = useResourceValue(SpaceContext.useContext())
  const [resetting, setResetting] = useState(false)
  const folder = linked?.folder ?? ''
  const reset = useCallback(async () => {
    if (!space || !folder) return
    setResetting(true)
    try {
      await space.resetFolderRoot(folder)
    } catch (err) {
      toast.error("Couldn't reset the linked folder", {
        description: err instanceof Error ? err.message : String(err),
      })
    } finally {
      setResetting(false)
    }
  }, [space, folder])

  if (!linked || !pathShowsLink(currentPath, linked.dest)) return null
  const notice = linkedFolderNotice(linked.observation)
  return (
    <>
      {notice ? (
        <LinkedFolderNoticeView
          notice={notice}
          onReset={space && folder ? () => void reset() : undefined}
          resetting={resetting}
        />
      ) : null}
      <DriveKeepFullCopy
        providerId={linked.providerId}
        linker={linked.observation.linker}
      />
    </>
  )
}
