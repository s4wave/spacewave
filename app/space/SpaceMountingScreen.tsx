import { LuCheck, LuRefreshCw } from 'react-icons/lu'

import { useRenderDelay } from '@s4wave/app/loading/useRenderDelay.js'
import spacewaveIcon from '@s4wave/web/images/spacewave-icon.png'
import { cn } from '@s4wave/web/style/utils.js'
import { BackButton } from '@s4wave/web/ui/BackButton.js'
import { DashboardButton } from '@s4wave/web/ui/DashboardButton.js'

import {
  spaceMountStageIndex,
  spaceMountStages,
  type SpaceMountStage,
} from './spaceMountStage.js'

interface SpaceMountingScreenProps {
  // stage is the current phase of the mount used to drive the checklist.
  stage: SpaceMountStage
  // detail is the live status line shown under the title. The line updates as
  // the backing watch advances through stages.
  detail: string
  // title overrides the default "Opening your space" status.
  title?: string
  // onBack renders a floating Back button in the top-left when provided.
  onBack?: () => void
  // onRetry renders a Retry button in the card footer, gated on a short
  // delay so fast loads never flash a Retry CTA.
  onRetry?: () => void
}

const RETRY_DELAY_MS = 5_000

// stageMeter is the meter fill class for each stage. The meter marks which
// phase is running, never measured bytes, so it stops short of full at the
// last phase.
const stageMeter: Record<SpaceMountStage, string> = {
  resolve: 'scale-x-12',
  mount: 'scale-x-38',
  sync: 'scale-x-64',
  ready: 'scale-x-90',
}

// SpaceMountingScreen presents watched mount progress as one card: the app
// icon, title and live detail line, a phase meter, the four phases as a
// checklist, and a footer that offers Retry once the mount runs long. It sits
// on the shared loading canvas so the handoff from app startup keeps its
// background.
export function SpaceMountingScreen({
  stage,
  detail,
  title = 'Opening your space',
  onBack,
  onRetry,
}: SpaceMountingScreenProps) {
  const slow = useRenderDelay(RETRY_DELAY_MS) && !!onRetry
  const currentIndex = spaceMountStageIndex(stage)
  return (
    <div
      className={cn(
        'swl-canvas',
        // With Back shown the canvas pads past it (16px inset, 24px target,
        // 16px gap) so short windows scroll instead of sliding the card
        // under it. Important beats the unlayered prerender canvas padding.
        onBack && 'pt-14!',
      )}
      data-state="active"
    >
      {onBack ? (
        <BackButton floating onClick={onBack}>
          Back
        </BackButton>
      ) : null}
      <section
        aria-labelledby="space-mounting-title"
        className="border-foreground/8 bg-background-card m-auto w-full max-w-105 shrink-0 overflow-hidden rounded-2xl border shadow-lg"
      >
        <div className="flex items-center gap-4 px-6 pt-6 pb-4">
          <img
            src={spacewaveIcon}
            alt=""
            width={48}
            height={48}
            className="size-12 shrink-0"
          />
          <div className="min-w-0 flex-1" aria-live="polite" aria-atomic="true">
            <h1
              id="space-mounting-title"
              className="text-foreground m-0 text-lg leading-snug font-semibold"
            >
              {title}
            </h1>
            <p className="text-text-muted text-header m-0 mt-0.5 truncate font-normal">
              {detail}
            </p>
          </div>
        </div>
        <div className="bg-foreground/8 mx-6 h-0.5 overflow-hidden rounded-full">
          <div
            className={cn(
              'bg-brand h-full origin-left transition-transform duration-500 ease-out motion-reduce:transition-none',
              stageMeter[stage],
            )}
          />
        </div>
        <ol
          aria-label="Steps"
          className="divide-foreground/4 m-0 list-none divide-y px-6 pt-3 pb-4"
        >
          {spaceMountStages.map((entry, i) => (
            <SpaceMountStep
              key={entry.id}
              label={entry.label}
              state={
                i < currentIndex
                  ? 'complete'
                  : i === currentIndex
                    ? 'active'
                    : 'pending'
              }
            />
          ))}
        </ol>
        <div className="border-foreground/6 flex min-h-14 items-center justify-between gap-3 border-t bg-black/15 px-6 py-3">
          <span className="text-text-muted text-xs">
            {slow
              ? 'This is taking longer than usual.'
              : `Step ${currentIndex + 1} of ${spaceMountStages.length}`}
          </span>
          {slow ? (
            <DashboardButton
              icon={<LuRefreshCw className="size-3.5" />}
              onClick={onRetry}
            >
              Retry
            </DashboardButton>
          ) : null}
        </div>
      </section>
    </div>
  )
}

type SpaceMountStepState = 'complete' | 'active' | 'pending'

// SpaceMountStep is one checklist row. Rows share fixed icon and status widths
// so the icon, label and status columns line up down the list, and every label
// state keeps at least 4.5:1 contrast on the card.
function SpaceMountStep({
  label,
  state,
}: {
  label: string
  state: SpaceMountStepState
}) {
  return (
    <li data-state={state} className="flex h-10 items-center gap-3 text-sm">
      <span
        className="grid size-5 shrink-0 place-items-center"
        aria-hidden="true"
      >
        {state === 'complete' ? (
          <span className="bg-brand/15 text-brand grid size-5 place-items-center rounded-full">
            <LuCheck className="size-3" strokeWidth={3} />
          </span>
        ) : state === 'active' ? (
          <span className="border-foreground/12 border-t-brand size-4 animate-spin rounded-full border-2 motion-reduce:animate-none" />
        ) : (
          <span className="border-foreground/25 size-4 rounded-full border" />
        )}
      </span>
      <span
        className={cn(
          'min-w-0 flex-1 truncate transition-colors',
          state === 'complete' && 'text-foreground-alt',
          state === 'active' && 'text-foreground font-semibold',
          state === 'pending' && 'text-text-muted',
        )}
      >
        {label}
      </span>
      <span
        className={cn(
          'w-18 shrink-0 text-right text-xs tabular-nums',
          state === 'active' ? 'text-brand' : 'text-text-muted',
        )}
      >
        {state === 'complete' ? 'Done' : state === 'active' ? 'Working' : ''}
      </span>
    </li>
  )
}
