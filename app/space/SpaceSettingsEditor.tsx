import { useCallback, useState } from 'react'

import { ObjectKeySelector } from '@s4wave/web/ui/ObjectKeySelector.js'
import {
  SettingsBlock,
  SettingsCard,
  SettingsSection,
} from '@s4wave/web/ui/SettingsSection.js'
import { toast } from '@s4wave/web/ui/toast.js'

import { SpaceContainerContext } from '@s4wave/web/contexts/space-container-context.js'
import { applySpaceIndexPath } from './space-settings.js'

interface SpaceSettingsEditorProps {
  // canEdit lets the reader choose the default view. Without it the view
  // shows as text.
  canEdit: boolean
}

// PendingIndexPath is an index path write the watched settings do not show yet.
interface PendingIndexPath {
  from: string
  to: string
}

// SpaceSettingsEditor is the General section of the Space settings: the
// default view, which is the object the Space opens to and is stored as the
// index path, and the way to the Space's keyboard shortcut overrides. The
// Space is renamed from the inspector header, so the name has no row here.
export function SpaceSettingsEditor({ canEdit }: SpaceSettingsEditorProps) {
  const { spaceState, spaceWorld, spaceWorldResource } =
    SpaceContainerContext.useContext()

  // The selector shows a chosen path from the moment it is picked. The choice
  // stays pending until the watched settings move off the path it replaced,
  // or the write fails and the selector falls back to the watched path.
  const indexPath = spaceState.settings?.indexPath ?? ''
  const [pending, setPending] = useState<PendingIndexPath | null>(null)
  const settled =
    !pending || pending.from !== indexPath || pending.to === indexPath
  if (pending && settled) setPending(null)
  const shownIndexPath = settled ? indexPath : pending.to

  const handleIndexPathChange = useCallback(
    async (newPath: string) => {
      if (!spaceWorld || newPath === shownIndexPath) return
      const choice = { from: indexPath, to: newPath }
      setPending(choice)
      try {
        await applySpaceIndexPath(spaceWorld, newPath)
      } catch (err) {
        setPending((cur) => (cur === choice ? null : cur))
        toast.error('Could not change the default view', {
          description: err instanceof Error ? err.message : String(err),
        })
      }
    },
    [spaceWorld, indexPath, shownIndexPath],
  )

  return (
    <SettingsSection title="General">
      <SettingsCard>
        <SettingsBlock>
          <div className="flex flex-wrap items-center gap-x-3 gap-y-2">
            <h3 className="text-foreground text-xs font-medium select-none">
              Default view
            </h3>
            <div className="min-w-0 flex-1 basis-48">
              {canEdit ? (
                <ObjectKeySelector
                  world={spaceWorldResource}
                  value={shownIndexPath}
                  onChange={(newPath) => void handleIndexPathChange(newPath)}
                  placeholder="No default view"
                />
              ) : (
                <div className="text-foreground text-xs">
                  {indexPath || 'Not set'}
                </div>
              )}
            </div>
          </div>
        </SettingsBlock>
      </SettingsCard>
    </SettingsSection>
  )
}
