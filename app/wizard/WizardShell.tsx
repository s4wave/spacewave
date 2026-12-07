import { type ReactNode } from 'react'
import { LuArrowLeft, LuCircleAlert, LuTrash2 } from 'react-icons/lu'

import { ViewerBar } from '@s4wave/web/object/ViewerBar.js'
import { ViewerStatus } from '@s4wave/web/object/ViewerStatus.js'
import { Button } from '@s4wave/web/ui/button.js'
import { cn } from '@s4wave/web/style/utils.js'

import { WizardGone } from './WizardGone.js'
import { WizardProgress } from './WizardProgress.js'
import type { WizardFinishState } from './wizard-finish.js'
import type { WizardCancelState } from './useWizardState.js'

// WizardAction is the one forward action the current step offers. ready says
// whether the step's input is complete, so the button is enabled only when a
// press can succeed. Finish derives its busy and Retry states from the finish
// state; Next carries its own busy flag for steps that open something first.
export type WizardAction =
  | {
      kind: 'next'
      onNext: () => void
      ready: boolean
      busy?: boolean
      label?: string
      busyLabel?: string
    }
  | {
      kind: 'finish'
      onFinish: () => void
      ready: boolean
      label?: string
      busyLabel?: string
    }
  | { kind: 'none' }

export interface WizardShellProps {
  // wizardKey is the wizard object's key, whose ending the gone state reads.
  wizardKey: string
  // icon marks the kind of object the wizard creates.
  icon?: ReactNode
  title: string
  // steps names each step in order. A single-step wizard omits it.
  steps?: readonly string[]
  step: number
  onBack: () => void
  canBack?: boolean
  // onCancel handles Delete wizard in the bar. cancel is the deletion state,
  // busy while the delete runs and with the reason beneath the bar on failure.
  onCancel: () => void
  cancel: WizardCancelState
  finish: WizardFinishState
  action: WizardAction
  // width lets long-form steps opt into the wide column.
  width?: 'default' | 'wide'
  children?: ReactNode
}

// finishBusy reports whether a Finish is running or has removed the wizard.
// Back, Delete and the action all wait on it.
function finishBusy(finish: WizardFinishState): boolean {
  return finish.status === 'finishing' || finish.status === 'done'
}

// FinishAlert is a failure notice in the step column. Its icon takes the bar's
// icon column, so the text starts under the bar's title.
function FinishAlert({ children }: { children: ReactNode }) {
  return (
    <p role="alert" className="text-destructive flex gap-2 text-xs">
      <LuCircleAlert aria-hidden className="mt-px size-3.5 shrink-0" />
      <span className="min-w-0">{children}</span>
    </p>
  )
}

/**
 * WizardFinishNotice says why the last Finish press did not finish. An input
 * the person can fix shows beside Finish. A failure keeps the wizard and the
 * input as they were, and Retry runs the Finish again. A plugin with no build
 * for this device says where the wizard can finish instead.
 */
function WizardFinishNotice({ finish }: { finish: WizardFinishState }) {
  switch (finish.status) {
    case 'unsupported':
      return (
        <FinishAlert>
          This wizard's plugin has no build for this device, so it cannot finish
          here. Open the Space on a device the plugin supports, or delete this
          wizard.
        </FinishAlert>
      )
    case 'failed':
      return <FinishAlert>Could not finish: {finish.error}</FinishAlert>
    case 'idle':
      if (!finish.message) return null
      return (
        <p role="alert" className="text-destructive text-xs">
          {finish.message}
        </p>
      )
    default:
      return null
  }
}

// actionButton derives the primary button from the step's action and the
// finish state, or null when no press on this device can move forward.
function actionButton(
  action: WizardAction,
  finish: WizardFinishState,
): { label: string; disabled: boolean; onClick: () => void } | null {
  switch (action.kind) {
    case 'none':
      return null
    case 'next':
      return {
        label: action.busy
          ? (action.busyLabel ?? 'Opening…')
          : (action.label ?? 'Next'),
        disabled: !action.ready || !!action.busy,
        onClick: action.onNext,
      }
    case 'finish':
      if (finish.status === 'unsupported') return null
      if (finishBusy(finish)) {
        return {
          label: action.busyLabel ?? 'Creating…',
          disabled: true,
          onClick: action.onFinish,
        }
      }
      return {
        label:
          finish.status === 'failed' ? 'Retry' : (action.label ?? 'Create'),
        disabled: !action.ready,
        onClick: action.onFinish,
      }
  }
}

/**
 * WizardShell lays out a wizard in its pane: the bar with Delete, the step
 * progress, the step's content in a scrolling column, and a footer pinned
 * below it with Back and the step's one forward action. The column keeps one
 * reading width at every pane size, and the footer lines up with it.
 */
export function WizardShell({
  wizardKey,
  icon,
  title,
  steps,
  step,
  onBack,
  canBack = true,
  onCancel,
  cancel,
  finish,
  action,
  width = 'default',
  children,
}: WizardShellProps) {
  // A wizard removed elsewhere can only be closed.
  if (finish.status === 'gone') {
    return <WizardGone wizardKey={wizardKey} />
  }

  // Delete is offered only while this view's own Finish is not removing the
  // wizard. A Finish in another tab makes the delete refuse as gone.
  const busy = finishBusy(finish)
  const button = actionButton(action, finish)
  const column = cn(
    'viewer-inset-x mx-auto w-full',
    width === 'wide' ? 'max-w-2xl' : 'max-w-lg',
  )

  return (
    <div className="flex h-full w-full flex-col">
      <ViewerBar
        icon={icon}
        title={title}
        actions={
          busy
            ? []
            : [
                {
                  id: 'delete',
                  label:
                    cancel.status === 'cancelling'
                      ? 'Deleting wizard…'
                      : 'Delete wizard',
                  icon: <LuTrash2 />,
                  iconOnly: true,
                  variant: 'destructive',
                  disabled: cancel.status === 'cancelling',
                  onClick: onCancel,
                },
              ]
        }
      />
      {cancel.status === 'failed' && (
        <ViewerStatus
          state="failed"
          message={`Could not delete the wizard: ${cancel.error}`}
        />
      )}
      <div className="min-h-0 flex-1 overflow-y-auto">
        <div
          className={cn(
            column,
            'flex flex-col gap-4 py-3 @pane-roomy:gap-6 @pane-roomy:py-6',
          )}
        >
          {steps && steps.length > 1 && (
            <WizardProgress steps={steps} step={step} />
          )}
          {children}
          <WizardFinishNotice finish={finish} />
        </div>
      </div>
      <div className="border-foreground/8 border-t">
        <div className={cn(column, 'flex items-center gap-2 py-2')}>
          {step > 0 && (
            <Button
              variant="ghost"
              size="sm"
              onClick={onBack}
              disabled={!canBack || busy}
            >
              <LuArrowLeft className="size-3.5" aria-hidden />
              Back
            </Button>
          )}
          {button && (
            <Button
              variant="brandOutline"
              size="sm"
              className="ml-auto"
              onClick={button.onClick}
              disabled={button.disabled}
            >
              {button.label}
            </Button>
          )}
        </div>
      </div>
    </div>
  )
}
