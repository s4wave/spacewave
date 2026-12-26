import { useCallback, useEffect, useMemo, useReducer, useRef } from 'react'

import {
  SOInviteMessage,
  SOParticipantRole,
} from '@s4wave/core/sobject/sobject.pb.js'
import type { CreateSpaceInviteResponse } from '@s4wave/sdk/session/session.pb.js'
import type { Session } from '@s4wave/sdk/session/session.js'
import { base58Encode } from '@s4wave/app/provider/spacewave/keypair-utils.js'
import { useCloudProviderConfig } from '@s4wave/app/provider/spacewave/useSpacewaveAuth.js'
import { buildInviteLink } from '@s4wave/app/urls.js'

// InviteRole is what an invited person may do in the Space.
export type InviteRole = 'reader' | 'writer'

// inviteRoles are the choices of the dialog's access control.
export const inviteRoles = [
  { value: 'reader', label: 'Can view' },
  { value: 'writer', label: 'Can edit' },
] as const

// participantRoles maps each invite role to the role its acceptance grants.
export const participantRoles: Record<InviteRole, SOParticipantRole> = {
  reader: SOParticipantRole.SOParticipantRole_READER,
  writer: SOParticipantRole.SOParticipantRole_WRITER,
}

// InviteLimits bound a code or link, like the CLI's --max-uses and --expires.
interface InviteLimits {
  // maxUses is the typed number of joins, blank or 0 for no limit.
  maxUses: string
  // expiresInHours is the time until the invite expires, 0 for never.
  expiresInHours: number
}

const defaultLimits: InviteLimits = { maxUses: '1', expiresInHours: 24 }

// expiryOptions are the lifetimes the dialog offers.
export const expiryOptions = [
  { hours: 1, label: '1 hour' },
  { hours: 24, label: '24 hours' },
  { hours: 7 * 24, label: '7 days' },
  { hours: 30 * 24, label: '30 days' },
  { hours: 0, label: 'Never' },
]

// parseMaxUses returns the typed limit, 0 for none, or null when it is not a
// whole number an invite can hold.
function parseMaxUses(text: string): number | null {
  const typed = text.trim()
  if (!/^\d*$/.test(typed)) return null
  const uses = Number(typed)
  return uses <= 0xffffffff ? uses : null
}

interface InviteState {
  role: InviteRole
  limits: InviteLimits
  inviteResp: CreateSpaceInviteResponse | null
  creating: boolean
  error: string | undefined
  copied: boolean
  username: string
  // sentTo is the username the last invite went to, blank before one is sent.
  sentTo: string
}

type InviteAction =
  | { type: 'reset' }
  | { type: 'role'; role: InviteRole }
  | { type: 'limits'; limits: Partial<InviteLimits> }
  | { type: 'creating' }
  | { type: 'created'; resp: CreateSpaceInviteResponse }
  | { type: 'error'; message: string }
  | { type: 'copied' }
  | { type: 'uncopied' }
  | { type: 'copy_error'; selected: boolean }
  | { type: 'username'; value: string }
  | { type: 'username_sent'; username: string }

// initialState offers the least access first, so nobody hands out editing by
// not noticing the choice.
const initialState: InviteState = {
  role: 'reader',
  limits: defaultLimits,
  inviteResp: null,
  creating: false,
  error: undefined,
  copied: false,
  username: '',
  sentTo: '',
}

function reducer(state: InviteState, action: InviteAction): InviteState {
  switch (action.type) {
    case 'reset':
      return initialState
    case 'role':
      // An invite grants the role it was created with, so a new role starts
      // over and the shown invite never disagrees with the choice.
      return {
        ...initialState,
        role: action.role,
        limits: state.limits,
        username: state.username,
      }
    case 'limits':
      // An invite keeps the limits it was created with, so new limits start
      // over too.
      return {
        ...initialState,
        role: state.role,
        limits: { ...state.limits, ...action.limits },
        username: state.username,
      }
    case 'creating':
      return { ...state, creating: true, error: undefined }
    case 'created':
      return { ...state, creating: false, inviteResp: action.resp }
    case 'error':
      return { ...state, creating: false, error: action.message }
    case 'copied':
      return { ...state, copied: true, error: undefined }
    case 'uncopied':
      return { ...state, copied: false }
    case 'copy_error':
      return {
        ...state,
        copied: false,
        error: action.selected
          ? "Couldn't copy. The text is selected, so you can copy it yourself."
          : "Couldn't copy to the clipboard.",
      }
    case 'username':
      return {
        ...state,
        username: action.value,
        sentTo: '',
        error: undefined,
      }
    case 'username_sent':
      return { ...state, creating: false, sentTo: action.username }
  }
}

/**
 * useInviteFlow owns the invite state of the dialog: creating a code or link,
 * sending a username invite, and copying the result to the clipboard.
 */
export function useInviteFlow(
  session: Session | null | undefined,
  spaceId: string,
  isCloudProvider: boolean,
) {
  const cloudProviderConfig = useCloudProviderConfig()
  const [state, dispatch] = useReducer(reducer, initialState)
  const copyGenerationRef = useRef(0)
  const copyTimerRef = useRef<ReturnType<typeof setTimeout> | null>(null)
  const mountedRef = useRef(true)
  // requestRef numbers the requests, so an answer that arrives after a reset
  // cannot change the invite started since.
  const requestRef = useRef(0)

  useEffect(() => {
    mountedRef.current = true
    return () => {
      mountedRef.current = false
      copyGenerationRef.current += 1
      if (copyTimerRef.current != null) clearTimeout(copyTimerRef.current)
    }
  }, [])

  const reset = useCallback(() => {
    requestRef.current += 1
    dispatch({ type: 'reset' })
  }, [])

  const setRole = useCallback(
    (role: InviteRole) => dispatch({ type: 'role', role }),
    [],
  )

  const setLimits = useCallback(
    (limits: Partial<InviteLimits>) => dispatch({ type: 'limits', limits }),
    [],
  )

  const setUsername = useCallback(
    (value: string) => dispatch({ type: 'username', value }),
    [],
  )

  const maxUses = parseMaxUses(state.limits.maxUses)
  const { expiresInHours } = state.limits
  const createInvite = useCallback(async () => {
    if (!session || maxUses === null) return
    const request = ++requestRef.current
    dispatch({ type: 'creating' })
    try {
      const resp = await session.createSpaceInvite({
        spaceId,
        role: participantRoles[state.role],
        maxUses,
        expiresAt: expiresInHours
          ? new Date(Date.now() + expiresInHours * 60 * 60 * 1000)
          : undefined,
      })
      if (request !== requestRef.current) return
      dispatch({ type: 'created', resp })
    } catch (err) {
      if (request !== requestRef.current) return
      dispatch({
        type: 'error',
        message:
          err instanceof Error ? err.message : 'Could not create the invite',
      })
    }
  }, [session, spaceId, state.role, maxUses, expiresInHours])

  const sendUsernameInvite = useCallback(async () => {
    const username = state.username.trim()
    if (!session || !username || !isCloudProvider) return
    const request = ++requestRef.current
    dispatch({ type: 'creating' })
    try {
      await session.spacewave.createSpaceTargetedInvitationByUsername(
        username,
        spaceId,
        state.role,
      )
      if (request !== requestRef.current) return
      dispatch({ type: 'username_sent', username })
    } catch (err) {
      if (request !== requestRef.current) return
      dispatch({
        type: 'error',
        message:
          err instanceof Error ? err.message : 'Could not send the invite',
      })
    }
  }, [isCloudProvider, session, spaceId, state.role, state.username])

  const inviteLink = useMemo(() => {
    if (!state.inviteResp?.inviteMessage) return ''
    const encoded = base58Encode(
      SOInviteMessage.toBinary(state.inviteResp.inviteMessage),
    )
    return buildInviteLink(cloudProviderConfig?.publicBaseUrl, encoded)
  }, [state.inviteResp, cloudProviderConfig?.publicBaseUrl])

  // copy puts text in the clipboard. When the browser refuses, it selects the
  // text in field for the person to copy.
  const copy = useCallback(
    async (text: string, field: HTMLInputElement | null) => {
      const generation = ++copyGenerationRef.current
      if (copyTimerRef.current != null) clearTimeout(copyTimerRef.current)
      try {
        await navigator.clipboard.writeText(text)
        if (!mountedRef.current || generation !== copyGenerationRef.current)
          return
        dispatch({ type: 'copied' })
        copyTimerRef.current = setTimeout(() => {
          if (!mountedRef.current || generation !== copyGenerationRef.current)
            return
          dispatch({ type: 'uncopied' })
          copyTimerRef.current = null
        }, 2000)
      } catch {
        if (!mountedRef.current || generation !== copyGenerationRef.current)
          return
        field?.focus()
        field?.select()
        dispatch({ type: 'copy_error', selected: !!field })
      }
    },
    [],
  )

  return {
    ...state,
    hasSession: !!session,
    // usernameSent reports whether the invite went to the username shown.
    usernameSent: !!state.sentTo && state.sentTo === state.username.trim(),
    // maxUses is the limit of a new invite, or null when it is not valid.
    maxUses,
    canCreate: !!session && !state.creating && maxUses !== null,
    shortCode: state.inviteResp?.shortCode ?? '',
    inviteLink,
    reset,
    setRole,
    setLimits,
    setUsername,
    createInvite,
    sendUsernameInvite,
    copy,
  }
}

export type InviteFlow = ReturnType<typeof useInviteFlow>
