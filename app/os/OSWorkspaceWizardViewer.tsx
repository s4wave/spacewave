import { useCallback, useMemo, useRef } from 'react'
import { LuCircleAlert, LuRefreshCw } from 'react-icons/lu'

import type { ObjectViewerComponentProps } from '@s4wave/web/object/object.js'
import { toast } from '@s4wave/web/ui/toast.js'

import { useWizardState } from '../wizard/useWizardState.js'
import { useWizardFinish } from '../wizard/wizard-finish.js'
import { WizardGone } from '../wizard/WizardGone.js'
import { WizardLoading } from '../wizard/WizardLoading.js'
import { useEditorAccess } from './editor-access.js'
import { osWorkspaceTargetKey } from './os-workspace-wizard.js'
import { OSHostProvider } from './OSHostProvider.js'
import { OSWorkspaceEditor } from './OSWorkspaceViewer.js'
import { pressClass } from './setup-styles.js'

/**
 * OSWorkspaceWizardViewer starts a new OS Config. It opens the OS Editor on
 * the key the wizard owns, so the person imports a project source, edits and
 * saves in the editor itself. The Worker's first Save writes the OS Config,
 * and the wizard then finishes with nothing left to create: it records the
 * OS Config as its ending, removes itself and opens the OS Config. Cancel on
 * the import form deletes the wizard.
 */
export function OSWorkspaceWizardViewer(props: ObjectViewerComponentProps) {
  const ws = useWizardState(props, undefined)
  const finish = useWizardFinish(ws)
  const access = useEditorAccess()
  const targetKey = useMemo(
    () => osWorkspaceTargetKey(ws.objectKey),
    [ws.objectKey],
  )

  // The saved OS Config finishes the wizard once; Retry runs it again.
  const pressed = useRef(false)
  const complete = useCallback(() => {
    void finish.finish(
      async () => ({
        creates: [],
        target: {
          openKey: targetKey,
          indexPath: targetKey,
          name: ws.localName,
        },
        targetMade: true,
      }),
      (target) => {
        toast.success(`Saved ${target.name || 'OS Config'}`)
        ws.navigateToObjects([target.openKey])
      },
    )
  }, [finish, targetKey, ws])
  const onSaved = useCallback(() => {
    if (pressed.current) return
    pressed.current = true
    complete()
  }, [complete])

  if (finish.state.status === 'gone')
    return <WizardGone wizardKey={ws.objectKey} />
  if (!ws.state) {
    return (
      <WizardLoading
        wizardKey={ws.objectKey}
        wizardGone={ws.wizardGone}
        detail="Preparing the OS Config."
      />
    )
  }

  return (
    <div className="flex h-full w-full flex-col">
      {finish.state.status === 'failed' && (
        <div
          role="alert"
          className="border-destructive/20 bg-destructive/5 text-destructive flex items-center gap-2 border-b px-3 py-2 text-xs"
        >
          <LuCircleAlert aria-hidden className="size-3.5 shrink-0" />
          <span className="min-w-0 flex-1">
            The OS Config is saved, but the wizard could not close:{' '}
            {finish.state.error}
          </span>
          <button type="button" onClick={complete} className={pressClass}>
            <LuRefreshCw aria-hidden />
            Try again
          </button>
        </div>
      )}
      <div className="min-h-0 flex-1">
        <OSHostProvider workspaceKey={targetKey} worldState={props.worldState}>
          <OSWorkspaceEditor
            workspaceKey={targetKey}
            worldState={props.worldState}
            access={access}
            onViewObject={(key) => ws.navigateToObjects([key])}
            onSaved={onSaved}
            onCancelNew={() => void ws.handleCancel()}
          />
        </OSHostProvider>
      </div>
    </div>
  )
}
