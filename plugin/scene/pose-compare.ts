import { Matrix4, Quaternion, Vector3 } from 'three'

import {
  ObservationStatus,
  type ComparedEstimate,
  type ComparedObservation,
  type PoseComparison,
  type PoseEstimateInput,
  type SourceDisagreement,
} from '@s4wave/sdk/scene/posetrack/posetrack.pb.js'
import type { Transform, Vec3 } from '@s4wave/sdk/scene/scene.pb.js'

import type { KeyedSet } from '@s4wave/sdk/world/entity-set.js'

import {
  composeFrames,
  localMatrix,
  type LiveTransform,
  type PlacedFrame,
} from './frame-tree.js'
import { FRESH_MS } from './live-poses.js'
import type { FrameMarker } from './SceneCanvas.js'

// ObservationSample is one source observation supplied to comparePosesAt.
export interface ObservationSample {
  source: string
  transform?: Transform
  observedAt: number
  confidence?: number
  calibrationRev: string
  gapped?: boolean
  stopped?: boolean
}

// EstimateSample is one separate estimate supplied to comparePosesAt.
export interface EstimateSample {
  source: string
  transform?: Transform
  observedAt: number
  confidence?: number
  rule: string
  inputs: readonly PoseEstimateInput[]
  flowgraphKey: string
  nodeId: string
  gapped?: boolean
  stopped?: boolean
}

// comparePosesAt builds a PoseComparison for frameKey at pinnedAtMs from raw
// source observations and separate linked estimates. The resulting proto
// drives both the 3D Scene comparison overlay and the canonical text readout.
// transformInReferenceFrame maps a parent-local Transform into a Scene's
// reference frame using parentMatrix without mutating tr.
export function transformInReferenceFrame(
  parentMatrix: Matrix4,
  tr: Transform,
): Transform {
  // Compose parentMatrix * localMatrix(tr) and decompose in 64-bit floats.
  const composed = parentMatrix.clone().multiply(localMatrix(tr))
  const pos = new Vector3()
  const quat = new Quaternion()
  const scl = new Vector3()
  composed.decompose(pos, quat, scl)
  const scale = (scl.x + scl.y + scl.z) / 3
  return {
    position: { x: pos.x, y: pos.y, z: pos.z },
    orientation: { x: quat.x, y: quat.y, z: quat.z, w: quat.w },
    scale: Number.isFinite(scale) && scale > 0 ? scale : 1,
  }
}

// comparePosesAt builds a PoseComparison for frameKey at pinnedAtMs from raw
// source observations and separate linked estimates, optionally recording the
// referenceFrameKey in which transforms are expressed.
export function comparePosesAt(
  frameKey: string,
  pinnedAtMs: number,
  observations: readonly ObservationSample[],
  estimates: readonly EstimateSample[],
  staleAfterMs: number = FRESH_MS,
  referenceFrameKey = '',
): PoseComparison {
  // Deduplicate observations per source keeping the newest observed timestamp.
  const latestObs = new Map<string, ObservationSample>()
  for (const obs of observations) {
    const prev = latestObs.get(obs.source)
    if (!prev || obs.observedAt >= prev.observedAt) {
      latestObs.set(obs.source, obs)
    }
  }

  // Project each raw observation against pinnedAtMs in sorted source order.
  const missingBySource = new Map<string, boolean>()
  let anyMissingCal = false
  const obsList: ComparedObservation[] = [...latestObs.values()]
    .sort((a, b) => a.source.localeCompare(b.source))
    .map((obs) => {
      const missingCal = obs.calibrationRev === ''
      missingBySource.set(obs.source, missingCal)
      if (missingCal) anyMissingCal = true
      const ageMs = obs.transform ? pinnedAtMs - obs.observedAt : 0
      const status = !obs.transform
        ? ObservationStatus.ABSENT
        : obs.stopped ||
            obs.gapped ||
            (staleAfterMs > 0 && ageMs > staleAfterMs)
          ? ObservationStatus.STALE
          : ObservationStatus.OBSERVED
      return {
        source: obs.source,
        transform: obs.transform,
        observedAt: obs.transform ? new Date(obs.observedAt) : undefined,
        ageMs: BigInt(Math.round(ageMs)),
        confidence: obs.confidence,
        calibrationRev: obs.calibrationRev,
        missingCalibration: missingCal,
        status,
      }
    })

  // Deduplicate separate estimates per source keeping the newest timestamp.
  const latestEst = new Map<string, EstimateSample>()
  for (const est of estimates) {
    const prev = latestEst.get(est.source)
    if (!prev || est.observedAt >= prev.observedAt) {
      latestEst.set(est.source, est)
    }
  }

  // Project each separate estimate and propagate missing input calibration.
  const estList: ComparedEstimate[] = [...latestEst.values()]
    .sort((a, b) => a.source.localeCompare(b.source))
    .map((est) => {
      const missingCal = est.inputs.some(
        (input) =>
          (input.calibrationRev ?? '') === '' ||
          missingBySource.get(input.source ?? '') === true,
      )
      if (missingCal) anyMissingCal = true
      const ageMs = est.transform ? pinnedAtMs - est.observedAt : 0
      const status = !est.transform
        ? ObservationStatus.ABSENT
        : est.stopped ||
            est.gapped ||
            (staleAfterMs > 0 && ageMs > staleAfterMs)
          ? ObservationStatus.STALE
          : ObservationStatus.OBSERVED
      return {
        source: est.source,
        transform: est.transform,
        observedAt: est.transform ? new Date(est.observedAt) : undefined,
        ageMs: BigInt(Math.round(ageMs)),
        confidence: est.confidence,
        rule: est.rule,
        inputs: [...est.inputs],
        flowgraphKey: est.flowgraphKey,
        nodeId: est.nodeId,
        missingCalibration: missingCal,
        status,
      }
    })

  // Compute pairwise Euclidean distances between raw observations with poses.
  const disagreements: SourceDisagreement[] = []
  for (let i = 0; i < obsList.length; i++) {
    const a = obsList[i]!
    if (!a.transform) continue
    for (let j = i + 1; j < obsList.length; j++) {
      const b = obsList[j]!
      if (!b.transform) continue
      const missingSources: string[] = []
      if (a.missingCalibration) missingSources.push(a.source ?? '')
      if (b.missingCalibration) missingSources.push(b.source ?? '')
      disagreements.push({
        sourceA: a.source ?? '',
        sourceB: b.source ?? '',
        distanceMeters: positionDistance(
          a.transform.position,
          b.transform.position,
        ),
        missingCalibration: missingSources.length > 0,
        missingCalibrationSources: missingSources,
      })
    }
  }

  return {
    frameKey,
    pinnedAt: new Date(pinnedAtMs),
    observations: obsList,
    estimates: estList,
    disagreements,
    missingCalibration: anyMissingCal,
    referenceFrameKey,
  }
}

// positionDistance computes the Euclidean distance in meters between a and b.
export function positionDistance(
  a: Vec3 | undefined,
  b: Vec3 | undefined,
): number {
  const dx = (a?.x ?? 0) - (b?.x ?? 0)
  const dy = (a?.y ?? 0) - (b?.y ?? 0)
  const dz = (a?.z ?? 0) - (b?.z ?? 0)
  return Math.hypot(dx, dy, dz)
}

// formatAgeMs formats an age in milliseconds concisely, matching Go FormatAge.
export function formatAgeMs(ageMs: number | bigint): string {
  const ms = Number(ageMs)
  if (Math.abs(ms) < 1000) return `${Math.round(ms)} ms`
  return `${(ms / 1000).toFixed(1)} s`
}

// formatPosition formats a Transform position in meters, matching Go.
export function formatPosition(tr: Transform | undefined): string {
  if (!tr) return 'pos unknown'
  const x = (tr.position?.x ?? 0).toFixed(3)
  const y = (tr.position?.y ?? 0).toFixed(3)
  const z = (tr.position?.z ?? 0).toFixed(3)
  return `pos (${x}, ${y}, ${z}) m`
}

// formatPoseComparison renders comparison as the canonical text readout shared
// with the Go SDK so the Scene and text readout report identical positions,
// ages, sources, distances apart and missing-calibration flags.
export function formatPoseComparison(comparison: PoseComparison): string {
  // Format header with frame key, optional reference frame, pinned time and units.
  const lines: string[] = [`Frame: ${comparison.frameKey ?? ''}`]
  if (comparison.referenceFrameKey) {
    lines.push(`Reference frame: ${comparison.referenceFrameKey}`)
  }
  lines.push(
    `Pinned at: ${comparison.pinnedAt ? comparison.pinnedAt.toISOString() : 'unset'} (units: m)`,
  )

  // Surface missing calibration prominently across observations and estimate inputs.
  const observations = comparison.observations ?? []
  const uncalibrated = uncalibratedSources(comparison)
  if (uncalibrated.length > 0) {
    lines.push(`Warning: missing calibration on ${uncalibrated.join(', ')}`)
  } else if (comparison.missingCalibration) {
    lines.push('Warning: missing calibration')
  }

  // Format each raw observation row.
  lines.push(`Observations (${observations.length}):`)
  for (const obs of observations) {
    const conf =
      obs.confidence === undefined ? 'none' : obs.confidence.toFixed(2)
    const cal = obs.missingCalibration ? 'missing' : (obs.calibrationRev ?? '')
    lines.push(
      `  - ${sourceLabel(obs.source)}: ${formatPosition(obs.transform)} | age ${formatAgeMs(obs.ageMs ?? 0n)} | confidence ${conf} | calibration ${cal} | ${statusLabel(obs.status)}`,
    )
  }

  // Format each pairwise disagreement row.
  const disagreements = comparison.disagreements ?? []
  lines.push(`Distances apart (${disagreements.length}):`)
  for (const d of disagreements) {
    const dist = `${(d.distanceMeters ?? 0).toFixed(3)} m`
    const suffix = d.missingCalibration
      ? ` (uncalibrated: ${(d.missingCalibrationSources ?? []).map(sourceLabel).join(', ')})`
      : ''
    lines.push(
      `  - ${sourceLabel(d.sourceA)} <-> ${sourceLabel(d.sourceB)}: ${dist}${suffix}`,
    )
  }

  // Format each separate estimate row with its linked inputs.
  const estimates = comparison.estimates ?? []
  lines.push(`Estimates (${estimates.length}):`)
  for (const est of estimates) {
    const rule = est.rule ? ` [${est.rule}]` : ''
    const conf =
      est.confidence === undefined ? 'none' : est.confidence.toFixed(2)
    const inputs =
      (est.inputs?.length ?? 0) === 0
        ? 'none'
        : est.inputs!.map((input) => sourceLabel(input.source)).join(', ')
    const calWarn = est.missingCalibration ? ' | missing input calibration' : ''
    lines.push(
      `  - ${sourceLabel(est.source)}${rule}: ${formatPosition(est.transform)} | age ${formatAgeMs(est.ageMs ?? 0n)} | confidence ${conf} | inputs: ${inputs}${calWarn} | ${statusLabel(est.status)}`,
    )
  }
  return `${lines.join('\n')}\n`
}

// uncalibratedSources returns sorted unique source labels lacking calibration
// across both raw observations and linked estimate inputs.
export function uncalibratedSources(comparison: PoseComparison): string[] {
  const names = new Set<string>()
  for (const obs of comparison.observations ?? []) {
    if (obs.missingCalibration) names.add(sourceLabel(obs.source))
  }
  for (const est of comparison.estimates ?? []) {
    for (const input of est.inputs ?? []) {
      if ((input.calibrationRev ?? '') === '') {
        names.add(sourceLabel(input.source))
      }
    }
  }
  return [...names].sort((a, b) => a.localeCompare(b))
}

// sourceLabel returns source or "(default)" when empty.
export function sourceLabel(source: string | undefined): string {
  return source ? source : '(default)'
}

// statusLabel formats ObservationStatus for the Scene UI and text readout.
export function statusLabel(status: ObservationStatus | undefined): string {
  switch (status) {
    case ObservationStatus.OBSERVED:
      return 'observed'
    case ObservationStatus.STALE:
      return 'stale'
    case ObservationStatus.ABSENT:
      return 'absent'
    default:
      return 'unknown'
  }
}

// buildComparisonMarkers constructs synthetic 3D markers for each competing
// raw observation and separate estimate in comparison, placed relative to the
// compared frame's parent evaluated via transformFn. Each synthetic marker
// uses a distinct non-moved frameKey so live.matrices() updates never collapse
// them onto the single primary frame pose or hide them during a gap.
export function buildComparisonMarkers(
  set: KeyedSet<PlacedFrame>,
  root: string,
  transformFn: LiveTransform,
  comparison: PoseComparison | null,
): FrameMarker[] {
  // Resolve the compared frame, its primary placed object, and its base frame matrix.
  if (!comparison?.frameKey) return []
  const comparedRow = set.rows.get(comparison.frameKey)
  const primaryObject = comparedRow?.objects[0]
  if (!comparedRow || !primaryObject) return []
  const baseKey = comparison.referenceFrameKey || comparedRow.parent || root
  const baseMatrix =
    baseKey === root
      ? new Matrix4()
      : composeFrames(set, root, transformFn, [baseKey]).get(baseKey)
  if (!baseMatrix) return []

  // Emit one marker per competing raw observation with a distinct synthetic key.
  const out: FrameMarker[] = []
  for (const obs of comparison.observations ?? []) {
    if (!obs.transform) continue
    const source = obs.source ?? ''
    out.push({
      id: `${comparison.frameKey} source:${source}`,
      frameKey: `${comparison.frameKey}#source:${source}`,
      objectKey: primaryObject.key,
      objectType: primaryObject.type,
      matrix: baseMatrix.clone().multiply(localMatrix(obs.transform)),
      shape: { kind: 'dot' },
      live: obs.status === ObservationStatus.STALE ? 'stale' : 'history',
    })
  }

  // Emit one marker per separate estimate with a distinct synthetic key.
  for (const est of comparison.estimates ?? []) {
    if (!est.transform) continue
    const source = est.source ?? ''
    out.push({
      id: `${comparison.frameKey} estimate:${source}`,
      frameKey: `${comparison.frameKey}#estimate:${source}`,
      objectKey: primaryObject.key,
      objectType: primaryObject.type,
      matrix: baseMatrix.clone().multiply(localMatrix(est.transform)),
      shape: { kind: 'dot' },
      live: est.status === ObservationStatus.STALE ? 'stale' : 'history',
    })
  }
  return out
}
