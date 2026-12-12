import { useCallback, useEffect, useReducer } from 'react'

import { useResourceValue } from '@aptre/bldr-sdk/hooks/useResource.js'
import type { Session } from '@s4wave/sdk/session/session.js'
import {
  GlobeRefusal,
  type StartGlobeSessionResponse,
} from '@s4wave/sdk/session/spacewave-session.pb.js'
import { SessionContext } from '@s4wave/web/contexts/resource-contexts.js'
import { useSessionInfo } from '@s4wave/web/hooks/useSessionInfo.js'

import {
  initialGround,
  reduceGround,
  type GroundEvent,
  type GroundState,
} from './scene-viewer-state.js'

// GlobeGround is the ground around the Scene's root frame and the press that
// opens another session after one failed or ended.
export interface GlobeGround {
  ground: GroundState
  reopen: () => void
}

// useGlobeGround drives the ground, as SceneGround.tla specifies it: while
// the root frame is anchored it asks the Spacewave session for one globe
// session per attempt, ends a shown session at its expiresAt, and asks again
// when a spent allowance returns at its retryAt. A session that is not a
// Spacewave Cloud session has no globe. Each answer names its attempt, so an
// answer the anchor or Reopen replaced changes nothing.
export function useGlobeGround(anchored: boolean): GlobeGround {
  const session = useResourceValue(SessionContext.useContext()) as
    | Session
    | null
    | undefined
  const info = useSessionInfo(session)
  const [ground, dispatch] = useReducer(reduceGround, initialGround)
  useEffect(() => dispatch({ type: 'anchored', anchored }), [anchored])

  // One request per attempt, once the session's provider is known. Each
  // request spends one of the account's sessions for the day.
  const opening = ground.kind === 'opening' ? ground.attempt : 0
  const known = !info.loading
  const infoError = info.error?.message ?? ''
  const cloud = info.providerId === 'spacewave' ? session : null
  useEffect(() => {
    if (!opening || !known) return
    if (infoError) {
      dispatch({ type: 'failed', attempt: opening, message: infoError })
      return
    }
    if (!cloud) {
      dispatch({ type: 'refused', attempt: opening, reason: 'account' })
      return
    }
    const abort = new AbortController()
    cloud.spacewave.startGlobeSession(abort.signal).then(
      (resp) => {
        if (!abort.signal.aborted) {
          dispatch(globeAnswer(resp, opening, Date.now()))
        }
      },
      (err: unknown) => {
        if (!abort.signal.aborted) {
          dispatch({ type: 'failed', attempt: opening, message: message(err) })
        }
      },
    )
    return () => abort.abort()
  }, [opening, known, infoError, cloud])

  // The session ends at its expiresAt; a spent allowance returns at retryAt.
  const deadline =
    ground.kind === 'shown'
      ? ground.session.expiresAt
      : ground.kind === 'limit'
        ? ground.retryAt
        : 0
  const at = ground.kind === 'shown' || ground.kind === 'limit' ? ground : null
  const kind = at?.kind
  const attempt = at?.attempt ?? 0
  useEffect(() => {
    if (!kind) return
    const event: GroundEvent =
      kind === 'shown'
        ? { type: 'expired', attempt }
        : { type: 'limitEnds', attempt }
    const timer = setTimeout(
      () => dispatch(event),
      Math.max(0, deadline - Date.now()),
    )
    return () => clearTimeout(timer)
  }, [kind, attempt, deadline])

  const reopen = useCallback(() => dispatch({ type: 'reopen' }), [])
  return { ground, reopen }
}

// DAY_MS is one UTC day, the allowance's period.
const DAY_MS = 24 * 60 * 60 * 1000

// globeAnswer is the ground event for the cloud's answer to attempt at now:
// an open session; a refusal that says why there is no globe; a spent
// allowance that waits until the time the cloud names, or the next UTC day;
// or the provider's failure.
export function globeAnswer(
  resp: StartGlobeSessionResponse,
  attempt: number,
  now: number,
): GroundEvent {
  const state = resp.state
  if (state?.case === 'opened') {
    const open = state.value.session
    return {
      type: 'opened',
      attempt,
      session: {
        root: open?.root ?? new Uint8Array(),
        tilesUrl: state.value.tilesUrl ?? '',
        ticket: open?.ticket ?? '',
        expiresAt: Number(open?.expiresAt ?? 0n),
      },
    }
  }
  if (state?.case !== 'refused') {
    return { type: 'failed', attempt, message: 'the cloud sent no session' }
  }
  switch (state.value.reason ?? GlobeRefusal.UNAVAILABLE) {
    case GlobeRefusal.UNAVAILABLE:
    case GlobeRefusal.DISABLED:
      return { type: 'refused', attempt, reason: 'disabled' }
    case GlobeRefusal.DENIED:
      return { type: 'refused', attempt, reason: 'denied' }
    case GlobeRefusal.ALLOWANCE: {
      const retryAt = Number(state.value.retryAtMs ?? 0n)
      return {
        type: 'limited',
        attempt,
        retryAt:
          retryAt > now ? retryAt : (Math.floor(now / DAY_MS) + 1) * DAY_MS,
      }
    }
    case GlobeRefusal.UPSTREAM:
      return { type: 'failed', attempt, message: 'the map provider failed' }
  }
}

function message(err: unknown): string {
  return err instanceof Error ? err.message : String(err)
}
