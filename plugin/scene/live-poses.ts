import { DeviceAvailabilityState } from '@s4wave/sdk/device/device.pb.js'
import type {
  Flowgraph,
  NodeTrackEvent,
} from '@s4wave/sdk/flowgraph/flowgraph.pb.js'
import {
  Poses,
  type PoseEstimateInput,
} from '@s4wave/sdk/scene/posetrack/posetrack.pb.js'
import type {
  LivePose,
  SpatialFrame,
  Transform,
} from '@s4wave/sdk/scene/scene.pb.js'

// FRESH_MS is how long a pose shows as live after it arrives. Poses carry
// their source's capture time, but the source's clock is another Device's,
// so freshness runs on this viewer's clock: a pose is fresh for a second
// after one with a newer capture time arrives.
export const FRESH_MS = 1000

// TrackState is the viewer's subscription to one pose track, as
// SceneEntity.tla's track and known variables name it: connecting until the
// Device admits it, open while units arrive, ended when the Device stopped
// serving it or the watch failed, and offline while the transport reports
// the Device gone.
export type TrackState =
  | { kind: 'connecting' }
  | { kind: 'open' }
  | { kind: 'ended'; message: string }
  | { kind: 'offline' }

// LiveState is what a live frame shows, SceneEntity.tla's LiveView: offline,
// connecting or ended from its track, then live for a pose under a second
// old, or stale holding the last pose, or the stored placement before one.
export type LiveState = 'connecting' | 'live' | 'stale' | 'ended' | 'offline'

// FrameView is what a tracked frame shows, SceneEntity.tla's views: its
// LiveState while the clock is live, and while scrubbed either its stored
// history at the shown time or a gap where nothing was stored.
export type FrameView = LiveState | 'history' | 'gap'

// TrackEvent is a watched event, or the viewer starting or failing a watch.
export type TrackEvent =
  | { kind: 'watch'; event: NodeTrackEvent }
  | { kind: 'subscribe' }
  | { kind: 'failed'; message: string }

// initialTrack is a track before its first event.
export const initialTrack: TrackState = { kind: 'connecting' }

// LiveObservation is one source's newest live reading of a SpatialFrame.
export interface LiveObservation {
  frameKey: string
  source: string
  transform: Transform
  capturedAt: number
  receivedAt: number
  freshUntil: number
  confidence?: number
  calibrationRev: string
}

// LiveEstimate is one separate live estimate of a SpatialFrame, linking its
// raw input observations without overwriting them.
export interface LiveEstimate {
  frameKey: string
  source: string
  transform: Transform
  capturedAt: number
  receivedAt: number
  freshUntil: number
  confidence?: number
  rule: string
  inputs: readonly PoseEstimateInput[]
  flowgraphKey: string
  nodeId: string
}

// LiveFeedSnapshot describes one tracked frame's status, last known transform,
// viewer-clock age and optional stop reason. A stopped, offline or stale feed
// keeps its last known transform and age and never reports live.
export interface LiveFeedSnapshot {
  state: LiveState
  transform?: Transform
  capturedAt?: number
  ageMs?: number
  source?: string
  calibrationRev?: string
  missingCalibration?: boolean
  message?: string
}

// hasRawControlBytes reports whether raw contains any ASCII control byte
// before trimming, protecting composite track keys from delimiter injection.
export function hasRawControlBytes(raw: string): boolean {
  for (let i = 0; i < raw.length; i += 1) {
    const code = raw.charCodeAt(i)
    if (code < 0x20 || code === 0x7f) return true
  }
  return false
}

// isStoppedLiveState reports whether view represents a stopped, offline or
// stale live feed that must show its last known position and age instead of a
// current live status.
export function isStoppedLiveState(
  view: FrameView | undefined,
): view is 'ended' | 'offline' | 'stale' {
  return view === 'ended' || view === 'offline' || view === 'stale'
}

// allLivePoses returns the deduplicated live pose feeds attached to frame,
// combining the primary livePose and any additional livePoses entries.
export function allLivePoses(frame: SpatialFrame | undefined): LivePose[] {
  // Return early when the frame is unset.
  if (!frame) return []

  // Collect the primary feed and extra feeds, skipping unset or duplicate keys.
  const seen = new Set<string>()
  const out: LivePose[] = []
  const add = (live: LivePose | undefined) => {
    if (!live?.flowgraphKey || !live.nodeId || !live.port) return
    if (
      hasRawControlBytes(live.flowgraphKey) ||
      hasRawControlBytes(live.nodeId) ||
      hasRawControlBytes(live.port)
    ) {
      return
    }
    const key = trackKey(live)
    if (seen.has(key)) return
    seen.add(key)
    out.push(live)
  }
  add(frame.livePose)
  for (const extra of frame.livePoses ?? []) add(extra)
  return out
}

// reduceTrack moves a track by one event. A unit or Opened that the server
// sent before it saw the Device go is ignored, so offline holds until the
// Device returns; any online report after an end subscribes again, as the
// server does.
export function reduceTrack(state: TrackState, ev: TrackEvent): TrackState {
  if (ev.kind === 'subscribe') return initialTrack
  if (ev.kind === 'failed') return { kind: 'ended', message: ev.message }
  const s = ev.event.state
  switch (s?.case) {
    case 'device': {
      const st = s.value.state ?? DeviceAvailabilityState.UNKNOWN
      if (st === DeviceAvailabilityState.OFFLINE) return { kind: 'offline' }
      if (st === DeviceAvailabilityState.UNKNOWN) {
        return { kind: 'ended', message: 'Its Device has no known peer.' }
      }
      return state.kind === 'offline' || state.kind === 'ended'
        ? initialTrack
        : state
    }
    case 'opened':
      return state.kind === 'connecting' ? { kind: 'open' } : state
    case 'ended':
      if (state.kind === 'offline') return state
      return {
        kind: 'ended',
        message: s.value.error || 'The track stopped.',
      }
    default:
      return state
  }
}

// trackKey names a pose track: the node port a LivePose points at.
export function trackKey(live: LivePose): string {
  return `${live.flowgraphKey ?? ''}\n${live.nodeId ?? ''}\n${live.port ?? ''}`
}

// parseTrackKey is the LivePose a trackKey names.
export function parseTrackKey(key: string): LivePose {
  const [flowgraphKey, nodeId, port] = key.split('\n')
  return { flowgraphKey, nodeId, port }
}

// Track is one followed pose track, its per-source observations, its separate
// estimates, and the object key of the TimeSeries that records it, if any.
interface Track {
  state: TrackState
  observations: Map<string, Map<string, LiveObservation>>
  estimates: Map<string, Map<string, LiveEstimate>>
  recorder?: string
}

// RECORDER_NODE_TYPE is the Flowgraph node type that stores a pose track.
export const RECORDER_NODE_TYPE = 'pose-recorder'

// findRecorder is the TimeSeries object key of a pose recorder node that
// the graph connects to the track's port, or undefined when none does or
// the recorder has no object yet.
export function findRecorder(
  graph: Flowgraph | undefined,
  live: LivePose,
): string | undefined {
  for (const conn of Object.values(graph?.connections ?? {})) {
    if (conn.outputNode !== live.nodeId || conn.outputPort !== live.port) {
      continue
    }
    const node = graph?.nodes?.[conn.inputNode ?? '']
    if (node?.typeId === RECORDER_NODE_TYPE && node.objectKey) {
      return node.objectKey
    }
  }
  return undefined
}

// LivePoses holds the live observations and separate estimates of a Scene's
// tracked frames outside React: the canvas reads them on every unit, while
// React re-renders only when a frame's LiveState changes. One timer, set for
// the earliest fresh pose's deadline, marks poses stale.
export class LivePoses {
  private readonly tracks = new Map<string, Track>()
  private readonly poseListeners = new Set<() => void>()
  private readonly stateListeners = new Set<() => void>()
  private statesVersion = 0
  private timer: ReturnType<typeof setTimeout> | undefined
  private timerAt = Infinity
  private checkedAt = -Infinity
  private newest = 0
  private newestReceivedAt = 0

  // now reads the viewer's clock in milliseconds.
  constructor(private readonly now: () => number = () => performance.now()) {}

  // subscribePoses calls onChange after a unit moves a frame.
  readonly subscribePoses = (onChange: () => void) => {
    this.poseListeners.add(onChange)
    return () => this.poseListeners.delete(onChange)
  }

  // subscribeStates calls onChange after a frame's LiveState changes.
  readonly subscribeStates = (onChange: () => void) => {
    this.stateListeners.add(onChange)
    return () => this.stateListeners.delete(onChange)
  }

  // getStatesVersion counts LiveState changes, for useSyncExternalStore.
  readonly getStatesVersion = () => this.statesVersion

  // dispatch applies one event to the track named by key.
  dispatch(key: string, ev: TrackEvent) {
    // Advance track connection state.
    const track = this.track(key)
    const next = reduceTrack(track.state, ev)
    let changed = next !== track.state
    track.state = next

    // Decode and apply observation and estimate batches when the track is open.
    if (
      ev.kind === 'watch' &&
      ev.event.state?.case === 'unit' &&
      next.kind === 'open'
    ) {
      const frame = ev.event.state.value.frame
      const poses = Poses.fromBinary(frame?.data ?? new Uint8Array())
      changed = this.apply(track, poses, frame?.keyframe ?? false) || changed
      for (const listener of this.poseListeners) listener()
    }
    if (changed) this.statesChanged()
  }

  // setRecorder records the TimeSeries that stores the track named by key.
  setRecorder(key: string, objectKey: string | undefined) {
    const track = this.track(key)
    if (track.recorder === objectKey) return
    track.recorder = objectKey
    this.statesChanged()
  }

  // recorder is the TimeSeries object key that stores a live pose track.
  recorder(live: LivePose): string | undefined {
    return this.tracks.get(trackKey(live))?.recorder
  }

  // recorders are the distinct TimeSeries object keys of the tracks, sorted.
  recorders(): string[] {
    const keys = new Set<string>()
    for (const track of this.tracks.values()) {
      if (track.recorder) keys.add(track.recorder)
    }
    return [...keys].sort()
  }

  // drop forgets a track no frame names any more.
  drop(key: string) {
    if (this.tracks.delete(key)) this.statesChanged()
  }

  // state is what a frame moved by live shows.
  state(live: LivePose, frameKey: string): LiveState {
    // Report non-open track states directly.
    const track = this.tracks.get(trackKey(live))
    const state = track?.state ?? initialTrack
    if (state.kind !== 'open') return state.kind

    // Report live if any observation on the track for frameKey is still fresh.
    const bySource = track?.observations.get(frameKey)
    if (!bySource) return 'stale'
    const now = this.now()
    for (const obs of bySource.values()) {
      if (obs.freshUntil > now) return 'live'
    }
    return 'stale'
  }

  // message is why a frame's track ended, or undefined.
  message(live: LivePose): string | undefined {
    const state = this.tracks.get(trackKey(live))?.state
    return state?.kind === 'ended' ? state.message : undefined
  }

  // transform is a frame's default newest live observation relative to its
  // parent, kept through stale, offline and ended so the marker holds its
  // last spot; or undefined before the first pose.
  transform(live: LivePose, frameKey: string): Transform | undefined {
    const bySource = this.tracks.get(trackKey(live))?.observations.get(frameKey)
    return primaryObservation(bySource)?.transform
  }

  // observations returns all live raw observations currently held for
  // frameKey across every watched track, ordered by source.
  observations(frameKey: string): LiveObservation[] {
    // Merge observations across tracks, keeping the newest capture per source.
    const merged = new Map<string, LiveObservation>()
    for (const track of this.tracks.values()) {
      const bySource = track.observations.get(frameKey)
      if (!bySource) continue
      for (const [source, obs] of bySource) {
        const prev = merged.get(source)
        if (!prev || obs.capturedAt > prev.capturedAt) merged.set(source, obs)
      }
    }

    // Return a fresh array ordered deterministically by source identifier.
    return [...merged.values()].sort((a, b) => a.source.localeCompare(b.source))
  }

  // estimates returns all separate live estimates currently held for frameKey
  // across every watched track, ordered by source.
  estimates(frameKey: string): LiveEstimate[] {
    // Merge estimates across tracks, keeping the newest capture per source.
    const merged = new Map<string, LiveEstimate>()
    for (const track of this.tracks.values()) {
      const bySource = track.estimates.get(frameKey)
      if (!bySource) continue
      for (const [source, est] of bySource) {
        const prev = merged.get(source)
        if (!prev || est.capturedAt > prev.capturedAt) merged.set(source, est)
      }
    }

    // Return a fresh array ordered deterministically by source identifier.
    return [...merged.values()].sort((a, b) => a.source.localeCompare(b.source))
  }

  // snapshot returns the current status, last known transform and viewer-clock
  // age of frameKey on live. A stopped, offline or stale feed keeps its last
  // known position and age and never reports live.
  snapshot(live: LivePose, frameKey: string): LiveFeedSnapshot {
    const state = this.state(live, frameKey)
    const message = this.message(live)
    const bySource = this.tracks.get(trackKey(live))?.observations.get(frameKey)
    const obs = primaryObservation(bySource)
    if (!obs) return { state, message }
    const ageMs = Math.max(0, Math.round(this.now() - obs.receivedAt))
    return {
      state,
      transform: obs.transform,
      capturedAt: obs.capturedAt,
      ageMs,
      source: obs.source,
      calibrationRev: obs.calibrationRev,
      missingCalibration: obs.calibrationRev === '',
      message,
    }
  }

  // observationStopped reports whether the newest observation of (frameKey,
  // source) comes from a track that is no longer live (ended, offline,
  // connecting or past FRESH_MS).
  observationStopped(frameKey: string, source: string): boolean {
    let bestObs: LiveObservation | undefined
    let bestTrack: Track | undefined
    for (const track of this.tracks.values()) {
      const obs = track.observations.get(frameKey)?.get(source)
      if (!obs) continue
      if (!bestObs || obs.capturedAt > bestObs.capturedAt) {
        bestObs = obs
        bestTrack = track
      }
    }
    if (!bestObs || !bestTrack) return true
    return bestTrack.state.kind !== 'open' || bestObs.freshUntil <= this.now()
  }

  // estimateStopped reports whether the newest estimate of (frameKey, source)
  // comes from a track that is no longer live (ended, offline, connecting or
  // past FRESH_MS).
  estimateStopped(frameKey: string, source: string): boolean {
    let bestEst: LiveEstimate | undefined
    let bestTrack: Track | undefined
    for (const track of this.tracks.values()) {
      const est = track.estimates.get(frameKey)?.get(source)
      if (!est) continue
      if (!bestEst || est.capturedAt > bestEst.capturedAt) {
        bestEst = est
        bestTrack = track
      }
    }
    if (!bestEst || !bestTrack) return true
    return bestTrack.state.kind !== 'open' || bestEst.freshUntil <= this.now()
  }

  // newestCapture is the latest capture time of any observation or estimate
  // applied, in milliseconds since the epoch on the source Device's clock, or 0.
  newestCapture(): number {
    return this.newest
  }

  // effectiveNowMs estimates the current time in the source clock's epoch by
  // advancing the newest received capture timestamp by the viewer-clock time
  // elapsed since it arrived, so a stopped feed's age grows honestly without
  // cross-device clock skew.
  effectiveNowMs(fallbackMs?: number): number {
    if (this.newest > 0) {
      const elapsed = Math.max(
        0,
        Math.round(this.now() - this.newestReceivedAt),
      )
      return this.newest + elapsed
    }
    return fallbackMs ?? Date.now()
  }

  // dispose stops the stale timer.
  dispose() {
    clearTimeout(this.timer)
  }

  // track is the track named by key, created before its first event.
  private track(key: string): Track {
    let track = this.tracks.get(key)
    if (!track) {
      track = {
        state: initialTrack,
        observations: new Map(),
        estimates: new Map(),
      }
      this.tracks.set(key, track)
    }
    return track
  }

  // apply records the observations and separate estimates a unit carries; a
  // keyframe also forgets records the track no longer serves. It reports
  // whether a frame turned fresh or left.
  private apply(track: Track, poses: Poses, keyframe: boolean): boolean {
    // Prepare destination maps, replacing them on a keyframe.
    const now = this.now()
    let turned = false
    const observations = keyframe
      ? new Map<string, Map<string, LiveObservation>>()
      : track.observations
    const estimates = keyframe
      ? new Map<string, Map<string, LiveEstimate>>()
      : track.estimates

    // Apply every raw observation keyed by (frameKey, source).
    for (const pose of poses.poses ?? []) {
      const frameKey = pose.frameKey ?? ''
      if (!frameKey || !pose.transform) continue
      const source = pose.source ?? ''
      const capturedAt = pose.capturedAt?.getTime() ?? 0
      if (capturedAt > this.newest) {
        this.newest = capturedAt
        this.newestReceivedAt = now
      }
      const calibrationRev = pose.calibrationRev ?? ''
      const prev = track.observations.get(frameKey)?.get(source)
      let freshUntil = prev?.freshUntil ?? 0
      let receivedAt = prev?.receivedAt ?? now
      if (!prev || capturedAt > prev.capturedAt) {
        if (freshUntil <= now) turned = true
        freshUntil = now + FRESH_MS
        receivedAt = now
      }
      if (prev && prev.calibrationRev !== calibrationRev) {
        turned = true
      }
      let bySource = observations.get(frameKey)
      if (!bySource) {
        bySource = new Map()
        observations.set(frameKey, bySource)
      }
      bySource.set(source, {
        frameKey,
        source,
        transform: pose.transform,
        capturedAt,
        receivedAt,
        freshUntil,
        confidence: pose.confidence,
        calibrationRev,
      })
    }

    // Apply every separate estimate keyed by (frameKey, source).
    for (const est of poses.estimates ?? []) {
      const frameKey = est.frameKey ?? ''
      if (!frameKey || !est.transform) continue
      const source = est.source ?? ''
      const capturedAt = est.capturedAt?.getTime() ?? 0
      if (capturedAt > this.newest) {
        this.newest = capturedAt
        this.newestReceivedAt = now
      }
      const inputs = est.inputs ?? []
      const prev = track.estimates.get(frameKey)?.get(source)
      let freshUntil = prev?.freshUntil ?? 0
      let receivedAt = prev?.receivedAt ?? now
      if (!prev || capturedAt > prev.capturedAt) {
        if (freshUntil <= now) turned = true
        freshUntil = now + FRESH_MS
        receivedAt = now
      }
      if (
        prev &&
        (prev.inputs.length !== inputs.length ||
          prev.inputs.some(
            (item, idx) =>
              (item.calibrationRev ?? '') !==
              (inputs[idx]?.calibrationRev ?? ''),
          ))
      ) {
        turned = true
      }
      let bySource = estimates.get(frameKey)
      if (!bySource) {
        bySource = new Map()
        estimates.set(frameKey, bySource)
      }
      bySource.set(source, {
        frameKey,
        source,
        transform: est.transform,
        capturedAt,
        receivedAt,
        freshUntil,
        confidence: est.confidence,
        rule: est.rule ?? '',
        inputs,
        flowgraphKey: est.flowgraphKey ?? '',
        nodeId: est.nodeId ?? '',
      })
    }

    // Detect frames removed by a keyframe and schedule the stale timer.
    if (
      observations.size < track.observations.size ||
      estimates.size < track.estimates.size
    ) {
      turned = true
    }
    track.observations = observations
    track.estimates = estimates
    if (turned) this.schedule(now + FRESH_MS)
    return turned
  }

  // schedule sets the stale timer for at unless it fires sooner.
  private schedule(at: number) {
    if (this.timerAt <= at) return
    clearTimeout(this.timer)
    this.timerAt = at
    this.timer = setTimeout(() => this.expire(), at - this.now())
  }

  // expire marks the poses whose second passed since the last check stale,
  // and sets the timer for the next fresh one.
  private expire() {
    // Clear the current timer and inspect every observation and estimate deadline.
    this.timer = undefined
    this.timerAt = Infinity
    const now = this.now()
    let next = Infinity
    let expired = false
    const check = (freshUntil: number) => {
      if (freshUntil > now) next = Math.min(next, freshUntil)
      else if (freshUntil > this.checkedAt) expired = true
    }
    for (const track of this.tracks.values()) {
      for (const bySource of track.observations.values()) {
        for (const obs of bySource.values()) check(obs.freshUntil)
      }
      for (const bySource of track.estimates.values()) {
        for (const est of bySource.values()) check(est.freshUntil)
      }
    }

    // Notify subscribers when any pose turned stale and arm the next deadline.
    this.checkedAt = now
    if (expired) this.statesChanged()
    if (next !== Infinity) this.schedule(next)
  }

  // statesChanged tells React a LiveState may have changed.
  private statesChanged() {
    this.statesVersion++
    for (const listener of this.stateListeners) listener()
  }
}

// primaryObservation chooses the default observation for a frame: unnamed
// legacy source first, otherwise the newest capture time with deterministic
// source tie-breaking.
function primaryObservation(
  bySource: Map<string, LiveObservation> | undefined,
): LiveObservation | undefined {
  // Return early when no observations exist or a legacy unnamed source is present.
  if (!bySource || bySource.size === 0) return undefined
  const legacy = bySource.get('')
  if (legacy) return legacy

  // Pick the newest observation by capture time, breaking ties by source.
  let best: LiveObservation | undefined
  for (const obs of bySource.values()) {
    if (
      !best ||
      obs.capturedAt > best.capturedAt ||
      (obs.capturedAt === best.capturedAt && obs.source < best.source)
    ) {
      best = obs
    }
  }
  return best
}
