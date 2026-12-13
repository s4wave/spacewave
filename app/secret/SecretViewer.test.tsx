import { cleanup, fireEvent, render, screen } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import type { Resource } from '@aptre/bldr-sdk/hooks/useResource.js'
import { SharedObjectHealthStatus } from '@s4wave/core/sobject/sobject.pb.js'
import type { SecretState } from '@s4wave/sdk/secret/secret.pb.js'
import type { IWorldState } from '@s4wave/sdk/world/world-state.js'

import { SecretViewer } from './SecretViewer.js'

const secretValue = 'production-token-must-never-render'
const { hookState } = vi.hoisted(() => ({
  hookState: {
    value: null as SecretState | null,
    loading: false,
    error: null as Error | null,
    retry: vi.fn(),
  },
}))

vi.mock('@s4wave/web/hooks/useAccessTypedHandle.js', () => ({
  useAccessTypedHandle: () => ({ value: {}, loading: false, error: null }),
}))

vi.mock('@aptre/bldr-sdk/hooks/useStreamingResource.js', () => ({
  useStreamingResource: () => hookState,
}))

function worldState(): Resource<IWorldState> {
  return {
    value: {} as IWorldState,
    loading: false,
    error: null,
    retry: vi.fn(),
  }
}

function renderViewer() {
  return render(
    <SecretViewer
      objectInfo={{
        info: {
          case: 'worldObjectInfo',
          value: {
            objectKey: 'credentials/matrix-bot',
            objectType: 'spacewave/secret',
          },
        },
      }}
      worldState={worldState()}
    />,
  )
}

function readyState(readable: boolean): SecretState {
  return {
    secret: {
      displayName: 'Matrix bot token',
      kind: 'matrix_access_token',
      nestedSharedObjectId: 'shared-object-redacted-ref',
      createdAt: new Date('2026-06-01T10:00:00Z'),
      updatedAt: new Date('2026-06-02T11:30:00Z'),
    },
    grantStatus: {
      participant: readable,
      readable,
      grantCount: readable ? 1 : 0,
    },
    health: { status: SharedObjectHealthStatus.READY },
    payload: { value: new TextEncoder().encode(secretValue) },
  } as SecretState
}

describe('SecretViewer', () => {
  beforeEach(() => {
    hookState.value = null
    hookState.loading = false
    hookState.error = null
    hookState.retry.mockClear()
  })
  afterEach(cleanup)

  it('keeps access unknown while the value storage opens', () => {
    hookState.value = {
      health: { status: SharedObjectHealthStatus.LOADING },
      grantStatus: { participant: false, readable: false, grantCount: 0 },
    }
    renderViewer()

    expect(screen.getByText('Value storage')).toBeDefined()
    expect(screen.getByText('Opening…')).toBeDefined()
    expect(screen.queryByText('You cannot read it')).toBeNull()
    expect(screen.queryByText('Not granted')).toBeNull()
    expect(screen.queryByText('Access grants')).toBeNull()
    // Opening storage is routine, so no notice draws.
    expect(screen.queryByTestId('secret-storage-notice')).toBeNull()
  })

  it.each([
    [SharedObjectHealthStatus.DEGRADED, 'Partly unavailable', /out of date/],
    [SharedObjectHealthStatus.CLOSED, 'Closed', /cannot be checked/],
  ] as const)(
    'notes unavailable value storage in plain words (%s)',
    (status, word, notice) => {
      hookState.value = { ...readyState(true), health: { status } }
      renderViewer()

      expect(screen.getByText(word)).toBeDefined()
      const row = screen.getByTestId('secret-storage-notice')
      expect(row.getAttribute('data-tone')).toBe('warning')
      expect(row.textContent).toMatch(notice)
      expect(screen.queryByText(/SharedObject/)).toBeNull()
    },
  )

  it.each([
    [false, 'You cannot read it', 'Not granted', '0'],
    [true, 'You can read it', 'Granted', '1'],
  ] as const)(
    'renders exact ready access state when readability is %s',
    (readable, readability, participant, grants) => {
      hookState.value = readyState(readable)
      renderViewer()

      expect(screen.getByText('Value')).toBeDefined()
      expect(screen.getByText(readability)).toBeDefined()
      expect(screen.getByText(participant)).toBeDefined()
      expect(screen.getByText(grants)).toBeDefined()
      expect(screen.getAllByText('Matrix bot token')).toHaveLength(2)
      expect(screen.getByText('••••••••••••')).toBeDefined()
      expect(screen.queryByText(secretValue)).toBeNull()
      expect(screen.queryByRole('button', { name: /reveal/i })).toBeNull()

      // Labels and the kind read as plain words, never internal names.
      expect(screen.getByText('Storage ID')).toBeDefined()
      expect(screen.getByText('Matrix access token')).toBeDefined()
      expect(screen.queryByText('matrix_access_token')).toBeNull()
      expect(screen.queryByText(/SharedObject/)).toBeNull()
      expect(screen.queryByTestId('secret-storage-notice')).toBeNull()
    },
  )

  it('shows retryable unavailable state when the stream completes without state', () => {
    renderViewer()

    expect(
      screen.getByText('This Secret has no details to show yet.'),
    ).toBeDefined()
    fireEvent.click(screen.getByRole('button', { name: 'Retry' }))
    expect(hookState.retry).toHaveBeenCalledTimes(1)
  })

  it('words a missing kind and missing storage plainly', () => {
    const state = readyState(true)
    hookState.value = {
      ...state,
      secret: { ...state.secret, kind: '', nestedSharedObjectId: '' },
    }
    renderViewer()

    expect(screen.getByText('Not set')).toBeDefined()
    expect(screen.getByText('Not set up yet')).toBeDefined()
  })

  it('hides stale metadata behind a retryable stream error', () => {
    hookState.value = readyState(true)
    hookState.error = new Error('stream failed')
    renderViewer()

    expect(
      screen.getByText("Could not load this Secret's details. Try again."),
    ).toBeDefined()
    expect(screen.queryByText('Matrix bot token')).toBeNull()
    expect(screen.queryByText('stream failed')).toBeNull()
    fireEvent.click(screen.getByRole('button', { name: 'Retry' }))
    expect(hookState.retry).toHaveBeenCalledTimes(1)
  })
})
