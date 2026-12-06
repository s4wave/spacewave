import { useMemo, useState } from 'react'

import { useResource } from '@aptre/bldr-sdk/hooks/useResource.js'
import type { PromQuery, PromTargets } from '@s4wave/sdk/prom/prom.js'
import {
  PanelKind,
  type Panel,
  type QueryResponse,
} from '@s4wave/sdk/prom/prom.pb.js'
import { useContainerDensity } from '@s4wave/web/hooks/useContainerDensity.js'
import { useLiveDeps } from '@s4wave/web/hooks/useWatchTypedHandle.js'

import {
  PromPanelView,
  type PanelActions,
  type PanelAnswer,
  type StaleTarget,
} from './PromPanelView.js'
import {
  minScrapeIntervalMs,
  panelStepMs,
  staleTargets,
  type TimeRange,
} from './prom-view.js'

// widthBucket rounds the measured width so a resize reruns the query only
// when the step would change noticeably.
const widthBucket = 100

export interface PromPanelProps {
  query: PromQuery
  // live is unset while query is a held handle: no query runs on it, and
  // the last answer stays until the next handle arrives.
  live: boolean
  panel: Panel
  range: TimeRange
  // targets is the latest target set. Each new set reruns the query, since a
  // target changes on each scrape commit.
  targets: PromTargets | null
  // nowMs is the wall clock, for naming targets that stopped scraping.
  nowMs: number
  hoverMs: number | null
  onHover: (ms: number | null) => void
  onOpenTarget?: (objectKey: string) => void
  actions?: PanelActions
}

// QueryAnswer is one run's answer over startMs to endMs.
interface QueryAnswer {
  resp: QueryResponse
  startMs: number
  endMs: number
  stepMs: number
}

// HeldAnswer is the last answer a panel drew, with the expression it
// answered.
interface HeldAnswer {
  expr: string
  isValue: boolean
  answer: QueryAnswer
}

// PromPanel runs a panel's expression over the time range, again after each
// target commit, and shows the answer. Every rerun changes the query's
// dependencies, and a resource drops its value with them, so the panel holds
// the last answer for its expression itself: it stays drawn while the next
// run loads, and under a run that fails, until a newer answer replaces it.
// Only the first run of an expression shows loading or its error alone.
export function PromPanel({
  query,
  live,
  panel,
  range,
  targets,
  nowMs,
  hoverMs,
  onHover,
  onOpenTarget,
  actions,
}: PromPanelProps) {
  const { ref, width, measured } = useContainerDensity()
  const bucket = Math.ceil(width / widthBucket) * widthBucket
  const isValue = panel.kind === PanelKind.VALUE
  const minStep = minScrapeIntervalMs(targets)
  const expr = panel.expr ?? ''

  // Rerun on each change of the expression, range, width or targets while
  // the handle is live.
  const result = useResource(
    async (signal) => {
      if (!live || !measured || !expr) return null
      const endMs = Date.now()
      const startMs = endMs - range.ms
      const stepMs = isValue ? 0 : panelStepMs(range.ms, bucket, minStep)
      const resp = await query.query(
        isValue
          ? { expr }
          : {
              expr,
              startMs: BigInt(startMs),
              endMs: BigInt(endMs),
              stepMs: BigInt(stepMs),
            },
        signal,
      )
      return { resp, startMs, endMs, stepMs }
    },
    useLiveDeps(live, [
      query,
      expr,
      isValue,
      range.ms,
      bucket,
      minStep,
      measured,
      targets,
    ]),
  )

  // Hold each new answer, dropping a held answer of another expression.
  const [held, setHeld] = useState<HeldAnswer | null>(null)
  const sameExpr = held?.expr === expr && held.isValue === isValue
  if (result.value && result.value !== held?.answer) {
    setHeld({ expr, isValue, answer: result.value })
  } else if (held && !sameExpr && !result.value) {
    setHeld(null)
  }
  const shown = result.value ?? (sameExpr ? held.answer : null)

  // Map the resource and the held answer to the panel's answer state.
  const answer = useMemo<PanelAnswer>(
    () => panelAnswer(shown, result.loading, result.error),
    [shown, result.loading, result.error],
  )

  // Name the stale targets the answer's series came from.
  const stale = useMemo<StaleTarget[]>(() => {
    if (!shown) return []
    return staleTargets(targets, shown.resp.series ?? [], nowMs).map(
      (objectKey) => ({
        objectKey,
        lastScrapeMs: Number(
          targets?.get(objectKey)?.status?.lastScrapeMs ?? 0n,
        ),
      }),
    )
  }, [targets, shown, nowMs])

  return (
    <div ref={ref} className="h-full min-w-0">
      <PromPanelView
        panel={panel}
        answer={expr ? answer : { state: 'error', message: 'empty expression' }}
        rangeLabel={range.id}
        stale={stale}
        nowMs={nowMs}
        width={Math.max(width - 10, 0)}
        hoverMs={hoverMs}
        onHover={onHover}
        onOpenTarget={onOpenTarget}
        actions={actions}
      />
    </div>
  )
}

// panelAnswer returns the panel's state from the answer it draws, if any,
// and its latest run: loading or failed. With an answer, a loading run
// refreshes it and a failed run is noted over it; without one, the run's
// state is the panel's.
function panelAnswer(
  shown: QueryAnswer | null,
  loading: boolean,
  error: Error | null,
): PanelAnswer {
  if (!shown) {
    return error
      ? { state: 'error', message: error.message }
      : { state: 'loading' }
  }
  return error
    ? { state: 'answered', ...shown, refreshing: false, failure: error.message }
    : { state: 'answered', ...shown, refreshing: loading }
}
