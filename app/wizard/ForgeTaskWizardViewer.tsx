import { useCallback, useEffect, useRef } from 'react'
import { LuListTodo } from 'react-icons/lu'

import type { ObjectViewerComponentProps } from '@s4wave/web/object/object.js'
import { toast } from '@s4wave/web/ui/toaster.js'
import { ForgeTaskCreateOp } from '@s4wave/core/forge/task/task.pb.js'
import { buildForgeObjectKey } from '../space/create-op-builders.js'

import { useWizardState } from './useWizardState.js'
import { useWizardFinish, WizardInputError } from './wizard-finish.js'
import { WizardNameField } from './WizardNameField.js'
import { WizardShell } from './WizardShell.js'
import { WizardLoading } from './WizardLoading.js'

// forgeTaskSteps names the task wizard's steps. Choosing a job opens the
// second.
const forgeTaskSteps = ['Job', 'Name'] as const

export const ForgeTaskWizardTypeID = 'wizard/forge/task'

// ForgeTaskWizardViewer is a custom wizard viewer for creating Forge Tasks.
// Step 0: select a job. Step 1: task name. Finalize creates the task linked to the job.
export function ForgeTaskWizardViewer(props: ObjectViewerComponentProps) {
  const ws = useWizardState(props, 'forge/task')
  const finish = useWizardFinish(ws)
  const { state, configEditor } = ws

  const config = configEditor.value as ForgeTaskCreateOp | undefined
  const selectedJob = config?.jobKey ?? ''

  // Auto-advance to step 1 when a job is selected.
  const prevJobRef = useRef(selectedJob)
  useEffect(() => {
    if (selectedJob && selectedJob !== prevJobRef.current) {
      const handle = ws.wizardResource.value
      if (handle) {
        void (async () => {
          await ws.persistDraftState()
          await handle.updateState({ step: 1 })
        })()
      }
    }
    prevJobRef.current = selectedJob
  }, [selectedJob, ws])

  const handleFinalize = useCallback(async () => {
    if (!state) return
    await finish.finish(
      async () => {
        // Check and save the draft and choose the key before the write
        // transaction opens, so it holds the writer only for the writes.
        if (!selectedJob || !ws.localName.trim()) {
          throw new WizardInputError('Choose a job and name the task')
        }
        await ws.persistDraftState()
        const taskKey = await buildForgeObjectKey(
          ws.spaceWorld,
          'forge/task/',
          ws.localName,
        )
        const opData = ForgeTaskCreateOp.toBinary({
          taskKey,
          name: ws.localName,
          jobKey: selectedJob,
          timestamp: new Date(),
        })
        return {
          creates: [
            { kind: 'op', opId: 'spacewave/forge/task/create', opData },
          ],
          target: { openKey: taskKey, indexPath: taskKey, name: ws.localName },
        }
      },
      (target) => {
        toast.success(`Created task ${target.name}`)
        ws.navigateToObjects([target.openKey])
      },
    )
  }, [finish, state, ws, selectedJob])

  const handleFinalizeClick = useCallback(() => {
    void handleFinalize()
  }, [handleFinalize])

  const handleCancel = useCallback(() => {
    void ws.handleCancel()
  }, [ws])

  if (!state) {
    return (
      <WizardLoading
        wizardKey={ws.objectKey}
        wizardGone={ws.wizardGone}
        detail="Initializing Forge task configuration."
      />
    )
  }

  // Picking a job advances, so only the name step has a forward action.
  const step = state.step ?? 0
  return (
    <WizardShell
      wizardKey={ws.objectKey}
      icon={<LuListTodo />}
      title="New Forge Task"
      steps={forgeTaskSteps}
      step={step}
      onBack={() => void ws.handleBack()}
      onCancel={handleCancel}
      cancel={ws.cancel}
      finish={finish.state}
      action={
        step === 0
          ? { kind: 'none' }
          : {
              kind: 'finish',
              onFinish: handleFinalizeClick,
              ready: !!selectedJob && !!ws.localName.trim(),
            }
      }
    >
      {step === 0 ? (
        configEditor.element
      ) : (
        <WizardNameField
          label="Task name"
          value={ws.localName}
          onChange={ws.handleUpdateName}
          help="Lowercase letters, numbers and hyphens."
        />
      )}
    </WizardShell>
  )
}
