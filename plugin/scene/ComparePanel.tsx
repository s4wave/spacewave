import type { PoseComparison } from '@s4wave/sdk/scene/posetrack/posetrack.pb.js'
import { FlowgraphTypeID } from '@s4wave/sdk/flowgraph/flowgraph_typeid.pb.js'

import {
  formatAgeMs,
  formatPoseComparison,
  formatPosition,
  sourceLabel,
  statusLabel,
  uncalibratedSources,
} from './pose-compare.js'
import type { PickedObject } from './SceneCanvas.js'

// ComparePanel renders a SpatialFrame's competing source observations,
// pairwise distances apart, missing-calibration warnings, separate linked
// estimates and the canonical text readout at one pinned time.
export function ComparePanel({
  comparison,
  onRepin,
  onClose,
  onOpen,
}: {
  comparison: PoseComparison
  onRepin?: () => void
  onClose: () => void
  onOpen?: (object: PickedObject) => void
}) {
  // Derive the canonical text readout from the same PoseComparison proto.
  const observations = comparison.observations ?? []
  const disagreements = comparison.disagreements ?? []
  const estimates = comparison.estimates ?? []
  const readout = formatPoseComparison(comparison)
  const pinnedLabel = comparison.pinnedAt
    ? comparison.pinnedAt.toISOString()
    : 'unset'

  // Collect uncalibrated source names across raw observations and estimate inputs.
  const uncalibrated = uncalibratedSources(comparison)

  return (
    <section
      aria-label={`Compare sources for ${comparison.frameKey ?? ''}`}
      data-testid="pose-comparison-panel"
      className="bg-background absolute inset-x-3 bottom-full mb-2 max-h-96 overflow-auto rounded border p-3 text-sm"
    >
      <div className="mb-2 flex flex-wrap items-center justify-between gap-2">
        <div>
          <strong className="font-medium">
            Compare sources: {comparison.frameKey}
            {comparison.referenceFrameKey
              ? ` (in ${comparison.referenceFrameKey})`
              : ''}
          </strong>
          <span className="text-foreground-alt ml-2 tabular-nums">
            Pinned {pinnedLabel} (m)
          </span>
        </div>
        <div className="flex items-center gap-2">
          {onRepin ? (
            <button type="button" className="underline" onClick={onRepin}>
              Pin now
            </button>
          ) : null}
          <button type="button" className="underline" onClick={onClose}>
            Close
          </button>
        </div>
      </div>

      {comparison.missingCalibration ? (
        <p
          role="alert"
          data-testid="missing-calibration-warning"
          className="mb-2 rounded border border-amber-500/40 bg-amber-500/10 px-2 py-1 text-xs"
        >
          {uncalibrated.length > 0
            ? `Calibration missing on ${uncalibrated.join(', ')}; positions are uncalibrated.`
            : 'Calibration missing; positions are uncalibrated.'}
        </p>
      ) : null}

      <div className="mb-2">
        <div className="text-foreground-alt mb-1 text-xs font-medium uppercase">
          Observations ({observations.length})
        </div>
        {observations.length === 0 ? (
          <p className="text-foreground-alt text-xs">
            No observations at this pinned time.
          </p>
        ) : (
          <ul
            aria-label="Compared observations"
            className="flex flex-col gap-1"
          >
            {observations.map((obs) => (
              <li
                key={obs.source ?? ''}
                data-source={obs.source ?? ''}
                data-missing-calibration={
                  obs.missingCalibration ? 'true' : 'false'
                }
                className="bg-background-secondary flex flex-wrap items-center justify-between gap-2 rounded px-2 py-1"
              >
                <span className="font-medium">{sourceLabel(obs.source)}</span>
                <span className="tabular-nums">
                  {formatPosition(obs.transform)}
                </span>
                <span className="text-foreground-alt tabular-nums">
                  age {formatAgeMs(obs.ageMs ?? 0n)}
                </span>
                <span className="text-foreground-alt tabular-nums">
                  confidence{' '}
                  {obs.confidence === undefined
                    ? 'none'
                    : obs.confidence.toFixed(2)}
                </span>
                <span className="text-foreground-alt">
                  calibration{' '}
                  {obs.missingCalibration
                    ? 'missing'
                    : (obs.calibrationRev ?? '')}
                </span>
                <span className="text-foreground-alt">
                  {statusLabel(obs.status)}
                </span>
              </li>
            ))}
          </ul>
        )}
      </div>

      {disagreements.length > 0 ? (
        <div className="mb-2">
          <div className="text-foreground-alt mb-1 text-xs font-medium uppercase">
            Distances apart ({disagreements.length})
          </div>
          <ul aria-label="Distances apart" className="flex flex-col gap-1">
            {disagreements.map((d) => (
              <li
                key={`${d.sourceA ?? ''}\0${d.sourceB ?? ''}`}
                data-distance-pair={`${sourceLabel(d.sourceA)}<->${sourceLabel(d.sourceB)}`}
                className="flex flex-wrap items-center justify-between gap-2 px-2 py-0.5 tabular-nums"
              >
                <span>
                  {sourceLabel(d.sourceA)} &lt;-&gt; {sourceLabel(d.sourceB)}
                </span>
                <span>
                  {(d.distanceMeters ?? 0).toFixed(3)} m
                  {d.missingCalibration
                    ? ` (uncalibrated: ${(d.missingCalibrationSources ?? []).map(sourceLabel).join(', ')})`
                    : ''}
                </span>
              </li>
            ))}
          </ul>
        </div>
      ) : null}

      {estimates.length > 0 ? (
        <div className="mb-2">
          <div className="text-foreground-alt mb-1 text-xs font-medium uppercase">
            Estimates ({estimates.length})
          </div>
          <ul aria-label="Compared estimates" className="flex flex-col gap-1">
            {estimates.map((est) => (
              <li
                key={est.source ?? ''}
                data-estimate={est.source ?? ''}
                className="bg-background-secondary flex flex-wrap items-center justify-between gap-2 rounded px-2 py-1"
              >
                <span className="font-medium">
                  {sourceLabel(est.source)}
                  {est.rule ? ` [${est.rule}]` : ''}
                </span>
                <span className="tabular-nums">
                  {formatPosition(est.transform)}
                </span>
                <span className="text-foreground-alt tabular-nums">
                  age {formatAgeMs(est.ageMs ?? 0n)}
                </span>
                <span className="text-foreground-alt tabular-nums">
                  confidence{' '}
                  {est.confidence === undefined
                    ? 'none'
                    : est.confidence.toFixed(2)}
                </span>
                <span className="text-foreground-alt">
                  inputs:{' '}
                  {(est.inputs?.length ?? 0) === 0
                    ? 'none'
                    : est.inputs!.map((i) => sourceLabel(i.source)).join(', ')}
                </span>
                {est.missingCalibration ? (
                  <span className="text-amber-500">
                    missing input calibration
                  </span>
                ) : null}
                <span className="text-foreground-alt">
                  {statusLabel(est.status)}
                </span>
                {est.flowgraphKey && onOpen ? (
                  <button
                    type="button"
                    className="underline"
                    onClick={() =>
                      onOpen({
                        objectKey: est.flowgraphKey!,
                        objectType: FlowgraphTypeID,
                      })
                    }
                  >
                    Open Flowgraph
                  </button>
                ) : null}
              </li>
            ))}
          </ul>
        </div>
      ) : null}

      <div>
        <div className="text-foreground-alt mb-1 text-xs font-medium uppercase">
          Text readout
        </div>
        <pre
          data-testid="pose-comparison-readout"
          className="bg-background-secondary overflow-x-auto rounded p-2 font-mono text-xs whitespace-pre"
        >
          {readout}
        </pre>
      </div>
    </section>
  )
}
