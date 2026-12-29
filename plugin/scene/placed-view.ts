import { Matrix4, Quaternion, Vector3 } from 'three'

import { CameraTypeID } from '@s4wave/sdk/camera/camera_typeid.pb.js'
import type { PoseComparison } from '@s4wave/sdk/scene/posetrack/posetrack.pb.js'
import type { LivePose, Transform } from '@s4wave/sdk/scene/scene.pb.js'
import type { KeyedSet } from '@s4wave/sdk/world/entity-set.js'

import {
  composeFrames,
  type LiveTransform,
  type PlacedFrame,
  type PlacedObject,
} from './frame-tree.js'
import {
  allLivePoses,
  isStoppedLiveState,
  type FrameView,
  type LiveFeedSnapshot,
  type LivePoses,
} from './live-poses.js'
import { tagLabel } from './place-picker-utils.js'
import {
  buildComparisonMarkers,
  comparePosesAt,
  formatAgeMs,
  formatPosition,
  transformInReferenceFrame,
} from './pose-compare.js'
import type { SceneHistory } from './pose-history.js'
import type { SceneClock } from './scene-clock.js'
import type { FrameMarker, LiveMatrices, MarkerShape } from './SceneCanvas.js'

// PlacedView is what the frame tree draws: a marker for each object placed
// in a frame that reaches the root, how many placed objects do not, and the
// keys of all of them, which the picker leaves out. live moves the markers
// under live frames between renders, or is null when there are none.
export interface PlacedView {
  markers: LabelledMarker[]
  canvasMarkers: FrameMarker[]
  unplaced: number
  objects: Set<string>
  live: LiveMatrices | null
}

// LabelledMarker is a marker with the name the placed things' list shows,
// why a live one is not live, and its last known position and age when
// stopped, offline or stale.
export interface LabelledMarker extends FrameMarker {
  label: string
  referenceFrame?: string
  liveSource?: string
  liveCalibrationRev?: string
  liveMissingCalibration?: boolean
  liveMessage?: string
  liveLastPosition?: Transform
  liveAgeMs?: number
}

// Scrubbed is the stored history a scrubbed clock shows.
export interface Scrubbed {
  clock: SceneClock
  history: SceneHistory
}

// liveLabels name each FrameView in the placed things' list and status notes.
export const liveLabels: Record<FrameView, string> = {
  connecting: 'Connecting',
  live: 'Live',
  stale: 'Not seen',
  ended: 'Stopped',
  offline: 'Offline',
  history: 'Recorded',
  gap: 'Not recorded',
}

// isNewerFeedSnapshot reports whether candidate supersedes current among feeds
// with the same liveness tier, preferring a transform and newer capture time.
function isNewerFeedSnapshot(
  candidate: LiveFeedSnapshot,
  current: LiveFeedSnapshot | undefined,
): boolean {
  if (!current) return true
  if (candidate.transform && !current.transform) return true
  if (!candidate.transform && current.transform) return false
  const candAt = candidate.capturedAt ?? -Infinity
  const currAt = current.capturedAt ?? -Infinity
  if (candAt !== currAt) return candAt > currAt
  return (candidate.source ?? '') < (current.source ?? '')
}

// selectFeedSnapshot chooses the representative live feed snapshot for a
// tracked frame across all attached pose feeds: the newest live feed first,
// otherwise the newest feed that holds a last known transform.
function selectFeedSnapshot(
  poses: LivePoses,
  feeds: readonly LivePose[],
  frameKey: string,
): LiveFeedSnapshot | undefined {
  let bestLive: LiveFeedSnapshot | undefined
  let fallback: LiveFeedSnapshot | undefined
  for (const feed of feeds) {
    const snap = poses.snapshot(feed, frameKey)
    if (snap.state === 'live') {
      if (isNewerFeedSnapshot(snap, bestLive)) bestLive = snap
    } else if (isNewerFeedSnapshot(snap, fallback)) {
      fallback = snap
    }
  }
  return bestLive ?? fallback
}

// liveTransform reads each live frame's pose from the exact winning feed
// selected by selectFeedSnapshot so spatial matrices and readouts agree.
function liveTransform(poses: LivePoses): LiveTransform {
  return (key, frame) => {
    const feeds = allLivePoses(frame)
    if (feeds.length === 0) return undefined
    return selectFeedSnapshot(poses, feeds, key)?.transform
  }
}

// historyTransform reads each live frame's stored pose at the clock's time
// from the recorder that stores its track, or null in a gap.
function historyTransform(
  poses: LivePoses,
  { clock, history }: Scrubbed,
): LiveTransform {
  return (key, frame) => {
    const feeds = allLivePoses(frame)
    if (feeds.length === 0) return undefined
    const t = clock.time()
    if (t === undefined) {
      return selectFeedSnapshot(poses, feeds, key)?.transform
    }
    for (const feed of feeds) {
      const tr = history.at(poses.recorder(feed), key, t)
      if (tr) return tr
    }
    return null
  }
}

// liveSource is the nearest frame from key up to the root that a pose track
// moves, or undefined.
function liveSource(
  set: KeyedSet<PlacedFrame>,
  key: string,
): { key: string; frame: PlacedFrame } | undefined {
  for (let depth = 0; key && depth <= set.keys.length; depth++) {
    const row = set.rows.get(key)
    if (!row) return undefined
    if (allLivePoses(row.frame).length > 0) return { key, frame: row }
    key = row.parent ?? ''
  }
  return undefined
}

// markerShape is how a placed object draws: a Camera as a frustum, a tag as
// a square of its printed size, and a Device or anything else as a dot.
function markerShape(object: PlacedObject): MarkerShape {
  if (object.type === CameraTypeID) return { kind: 'frustum' }
  if (object.tag?.size) return { kind: 'square', size: object.tag.size }
  return { kind: 'dot' }
}

// placedView composes the frame tree into markers, each live frame at its
// newest pose. The root itself holds the splat, so it has no marker. A
// marker under a live frame shows that frame's LiveState, or while scrubbed
// its stored history at the shown time or a gap, moving as the clock does.
export function placedView(
  set: KeyedSet<PlacedFrame> | null | undefined,
  root: string,
  poses: LivePoses,
  scrubbed: Scrubbed | null,
  comparison: PoseComparison | null,
): PlacedView {
  const view: PlacedView = {
    markers: [],
    canvasMarkers: [],
    unplaced: 0,
    objects: new Set(),
    live: null,
  }
  if (!set) return view
  const live = liveTransform(poses)
  const moved = new Set<string>()
  for (const [frameKey, pose] of composeFrames(set, root, live)) {
    const objects = set.rows.get(frameKey)?.objects ?? []
    if (frameKey === root || objects.length === 0) continue
    for (const object of objects) view.objects.add(object.key)
    if (!pose) {
      view.unplaced += objects.length
      continue
    }
    const source = liveSource(set, frameKey)
    const feeds = allLivePoses(source?.frame.frame)
    const snap = source
      ? selectFeedSnapshot(poses, feeds, source.key)
      : undefined
    if (feeds.length > 0) moved.add(frameKey)
    let lastPosition: Transform | undefined
    if (snap?.transform) {
      const pos = new Vector3()
      const quat = new Quaternion()
      const scl = new Vector3()
      pose.decompose(pos, quat, scl)
      const scale = (scl.x + scl.y + scl.z) / 3
      lastPosition = {
        position: { x: pos.x, y: pos.y, z: pos.z },
        orientation: { x: quat.x, y: quat.y, z: quat.z, w: quat.w },
        scale: Number.isFinite(scale) && scale > 0 ? scale : 1,
      }
    }
    for (const object of objects) {
      view.markers.push({
        id: `${frameKey} ${object.key}`,
        frameKey,
        objectKey: object.key,
        objectType: object.type,
        matrix: pose,
        shape: markerShape(object),
        label: object.tag ? tagLabel(object.tag) : object.key,
        referenceFrame: root,
        liveSource: snap?.source,
        liveCalibrationRev: snap?.calibrationRev,
        liveMissingCalibration: snap?.missingCalibration,
        live: snap?.state,
        liveMessage: snap?.message,
        liveLastPosition: lastPosition,
        liveAgeMs: snap?.ageMs,
      })
    }
  }

  // Evaluate comparison markers in the same frame tree mode (past when
  // scrubbed, live otherwise) and keep them separate from PlacedList and moved.
  const past = scrubbed ? historyTransform(poses, scrubbed) : null
  const comparisonMarkers = buildComparisonMarkers(
    set,
    root,
    past ?? live,
    comparison,
  )
  view.canvasMarkers = [...view.markers, ...comparisonMarkers]
  if (moved.size === 0) return view
  if (!scrubbed || !past) {
    view.live = {
      subscribe: poses.subscribePoses,
      matrices: () => composeFrames(set, root, live, moved),
      capturedAt: () => poses.newestCapture(),
    }
    return view
  }

  // A scrubbed marker shows what history stores at the shown time.
  const shown = composeFrames(set, root, past, moved)
  for (const marker of view.markers) {
    if (!marker.live) continue
    const shownPose = shown.get(marker.frameKey)
    if (shownPose) marker.matrix = shownPose
    marker.live = shownPose ? 'history' : 'gap'
    marker.liveMessage = undefined
    marker.liveLastPosition = undefined
    marker.liveAgeMs = undefined
  }
  view.canvasMarkers = [...view.markers, ...comparisonMarkers]
  view.live = {
    subscribe: (onChange) => {
      const ticks = scrubbed.clock.subscribeTicks(onChange)
      const stored = scrubbed.history.subscribe(onChange)
      return () => {
        ticks()
        stored()
      }
    },
    matrices: () => composeFrames(set, root, past, moved),
    capturedAt: () => 0,
  }
  return view
}

// buildSceneComparison constructs a PoseComparison for frameKey at pinnedAtMs
// from recorded history when scrubbed (or when live feeds are absent) and from
// live pose tracks otherwise. Stopped, offline or stale live feeds always mark
// their observations and estimates stopped so they never appear current.
export function buildSceneComparison(
  frameKey: string,
  pinnedAtMs: number,
  history: SceneHistory,
  poses: LivePoses,
  liveMode: boolean,
  frames?: KeyedSet<PlacedFrame> | null,
  root?: string,
): PoseComparison {
  // Resolve the parent-to-root matrix when a Scene frame tree and root are supplied.
  let parentMatrix: Matrix4 | null = null
  let referenceFrameKey = ''
  if (frames && root) {
    const row = frames.rows.get(frameKey)
    if (row) {
      referenceFrameKey = root
      if (frameKey === root || !row.parent || row.parent === root) {
        parentMatrix = new Matrix4()
      } else {
        const parentTransform: LiveTransform = liveMode
          ? liveTransform(poses)
          : (key, frame) => {
              const feeds = allLivePoses(frame)
              if (feeds.length === 0) return undefined
              for (const feed of feeds) {
                const tr = history.at(poses.recorder(feed), key, pinnedAtMs)
                if (tr) return tr
              }
              return history.observationsAt(key, pinnedAtMs)[0]?.transform
            }
        const resolved = composeFrames(frames, root, parentTransform, [
          row.parent,
        ]).get(row.parent)
        if (resolved) parentMatrix = resolved
      }
    }
  }

  // Read recorded or live raw observations and map into root when resolved.
  const histObs = liveMode ? [] : history.observationsAt(frameKey, pinnedAtMs)
  const histEst = liveMode ? [] : history.estimatesAt(frameKey, pinnedAtMs)
  const rawObservations =
    histObs.length > 0
      ? histObs
      : poses.observations(frameKey).map((obs) => ({
          source: obs.source,
          transform: obs.transform,
          observedAt: obs.capturedAt,
          confidence: obs.confidence,
          calibrationRev: obs.calibrationRev,
          stopped: poses.observationStopped(frameKey, obs.source),
        }))
  const rawEstimates =
    histEst.length > 0
      ? histEst
      : poses.estimates(frameKey).map((est) => ({
          source: est.source,
          transform: est.transform,
          observedAt: est.capturedAt,
          confidence: est.confidence,
          rule: est.rule,
          inputs: est.inputs,
          flowgraphKey: est.flowgraphKey,
          nodeId: est.nodeId,
          stopped: poses.estimateStopped(frameKey, est.source),
        }))

  // Express observation and estimate transforms in the Scene's reference frame.
  const observations = parentMatrix
    ? rawObservations.map((obs) => ({
        ...obs,
        transform: obs.transform
          ? transformInReferenceFrame(parentMatrix, obs.transform)
          : undefined,
      }))
    : rawObservations
  const estimates = parentMatrix
    ? rawEstimates.map((est) => ({
        ...est,
        transform: est.transform
          ? transformInReferenceFrame(parentMatrix, est.transform)
          : undefined,
      }))
    : rawEstimates
  return comparePosesAt(
    frameKey,
    pinnedAtMs,
    observations,
    estimates,
    undefined,
    parentMatrix ? referenceFrameKey : '',
  )
}

// stoppedFeedSummary formats one stopped, offline or stale marker's last
// position and age so the Scene never displays a stopped feed as current.
export function stoppedFeedSummary(marker: LabelledMarker): string | null {
  if (!isStoppedLiveState(marker.live)) return null
  const label = liveLabels[marker.live]
  if (!marker.liveLastPosition) return `${marker.label}: ${label}`
  const pos = formatPosition(marker.liveLastPosition)
  const age = formatAgeMs(BigInt(marker.liveAgeMs ?? 0))
  return `${marker.label}: ${label}, last ${pos}, age ${age}`
}

// placedNotes are the lines about placed things the tree cannot show, plus
// stopped, offline or stale live feeds with their last known position and age.
export function placedNotes(
  unplaced: number,
  frameError?: string,
  markers: readonly LabelledMarker[] = [],
): string[] {
  const notes: string[] = []
  if (frameError) notes.push(`Could not read the placed things: ${frameError}`)
  if (unplaced === 1) notes.push('1 placed thing is not attached to this room')
  else if (unplaced) {
    notes.push(`${unplaced} placed things are not attached to this room`)
  }
  for (const marker of markers) {
    const summary = stoppedFeedSummary(marker)
    if (summary) notes.push(summary)
  }
  return notes
}
