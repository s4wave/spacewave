import React from 'react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import {
  cleanup,
  fireEvent,
  render,
  screen,
  waitFor,
} from '@testing-library/react'

import {
  SshHostProbeState,
  type SshHost,
} from '@s4wave/sdk/sshhost/sshhost.pb.js'
import {
  CreateTerminalOp,
  TerminalTargetKind,
} from '@s4wave/sdk/terminal/terminal.pb.js'
import { keysWorld } from '@s4wave/web/test/world-query.js'

import type { SshDelegateCandidate } from './ssh-route.js'

const h = vi.hoisted(() => ({
  isDesktop: true,
  delegates: [] as SshDelegateCandidate[],
  streamRetry: vi.fn(),
  applyWorldOp: vi.fn().mockResolvedValue({ seqno: 1n, sysErr: false }),
  deleteObject: vi.fn().mockResolvedValue({ deleted: true }),
  navigateToObjects: vi.fn(),
  objects: [{ objectKey: 'terminal/prod-ssh-terminal-1' }],
}))

function defaultState(): SshHost {
  return {
    label: 'Prod SSH',
    endpoint: {
      host: 'prod.example.com',
      port: 2222,
      username: 'deploy',
    },
    credentials: {
      privateKeySecretObjectKey: 'secrets/ssh/prod-key',
      passphraseSecretObjectKey: 'secrets/ssh/prod-passphrase',
    },
    hostKeyPins: [
      {
        algorithm: 'ssh-ed25519',
        sha256Fingerprint: 'SHA256:example',
        acceptedByPeerId: '12D3KooWReviewer',
      },
    ],
    lastStatus: {
      state: SshHostProbeState.READY,
      message: 'probe ok',
    },
  }
}

let currentState: SshHost | undefined = defaultState()

vi.mock('./useSshDelegates.js', () => ({
  useSshDelegates: () => h.delegates,
}))

vi.mock('@aptre/bldr', () => ({
  get isDesktop() {
    return h.isDesktop
  },
}))

vi.mock('@s4wave/web/hooks/useAccessTypedHandle.js', () => ({
  useAccessTypedHandle: () => ({
    value: {
      watchSshHostState: vi.fn(),
    },
    loading: false,
    error: null,
    retry: vi.fn(),
  }),
}))

vi.mock('@aptre/bldr-sdk/hooks/useStreamingResource.js', () => ({
  useStreamingResource: () => ({
    value: currentState,
    loading: false,
    error: null,
    retry: h.streamRetry,
  }),
}))

vi.mock('@s4wave/web/contexts/SpaceContainerContext.js', () => ({
  SpaceContainerContext: {
    useContext: () => ({
      spaceWorld: {
        ...keysWorld(() => h.objects.map((obj) => obj.objectKey)),
        applyWorldOp: h.applyWorldOp,
        deleteObject: h.deleteObject,
      },
      navigateToObjects: h.navigateToObjects,
    }),
  },
}))

import { SshHostViewer } from './SshHostViewer.js'
import { CreateTerminalOpTypeID } from '@s4wave/sdk/terminal/terminal_typeid.pb.js'

describe('SshHostViewer', () => {
  beforeEach(() => {
    h.isDesktop = true
    h.delegates = []
    currentState = defaultState()
    h.deleteObject.mockClear()
    h.objects = [{ objectKey: 'terminal/prod-ssh-terminal-1' }]
  })

  afterEach(() => {
    cleanup()
    vi.clearAllMocks()
    currentState = undefined
  })

  it('renders SSH-only endpoint, trust, credential health, and probe status', () => {
    render(
      <SshHostViewer
        objectInfo={{
          info: {
            case: 'worldObjectInfo',
            value: {
              objectKey: 'hosts/prod',
              objectType: 'spacewave/ssh-host',
            },
          },
        }}
        worldState={{
          value: null,
          loading: false,
          error: null,
          retry: vi.fn(),
        }}
      />,
    )

    expect(screen.getByText('Prod SSH')).toBeTruthy()
    expect(screen.getByText('SSH-only')).toBeTruthy()
    expect(screen.getAllByText('Ready')).toHaveLength(2)
    expect(screen.getByText('prod.example.com:2222')).toBeTruthy()
    expect(screen.getByText('deploy')).toBeTruthy()
    expect(screen.getByText('Connected and host key verified.')).toBeTruthy()
    expect(screen.getAllByText('Private key linked')).toHaveLength(2)
    expect(screen.getByText(/secrets\/ssh\/prod-key/)).toBeTruthy()
    expect(screen.getByText(/secrets\/ssh\/prod-passphrase/)).toBeTruthy()
    expect(screen.getByText('SHA256:example')).toBeTruthy()
    expect(screen.getByRole('button', { name: /open terminal/i })).toBeTruthy()
    expect(screen.queryByRole('button', { name: /install agent/i })).toBeNull()
    expect(h.applyWorldOp).not.toHaveBeenCalled()
    expect(h.navigateToObjects).not.toHaveBeenCalled()
    expect(screen.queryByText('Online')).toBeNull()
    expect(screen.queryByText('Update')).toBeNull()
    expect(screen.queryByText(/Forge/)).toBeNull()
  })

  it('projects a timeout as Failed even when the probe state says Ready', () => {
    currentState = {
      ...defaultState(),
      lastStatus: {
        state: SshHostProbeState.READY,
        error: 'context deadline exceeded',
      },
    }

    render(
      <SshHostViewer
        objectInfo={{
          info: {
            case: 'worldObjectInfo',
            value: {
              objectKey: 'hosts/prod',
              objectType: 'spacewave/ssh-host',
            },
          },
        }}
        worldState={{
          value: null,
          loading: false,
          error: null,
          retry: vi.fn(),
        }}
      />,
    )

    expect(screen.getAllByText('Failed')).toHaveLength(2)
    expect(screen.queryByText('Ready')).toBeNull()
    expect(
      screen.getByText(
        'The last connection attempt timed out. Check the host and network, then try again.',
      ),
    ).toBeTruthy()
    expect(screen.queryByText('context deadline exceeded')).toBeNull()
  })

  it('creates a Terminal object with an SSH Host target', async () => {
    render(
      <SshHostViewer
        objectInfo={{
          info: {
            case: 'worldObjectInfo',
            value: {
              objectKey: 'hosts/prod',
              objectType: 'spacewave/ssh-host',
            },
          },
        }}
        worldState={{
          value: null,
          loading: false,
          error: null,
          retry: vi.fn(),
        }}
      />,
    )

    fireEvent.click(screen.getByRole('button', { name: /open terminal/i }))

    await waitFor(() =>
      expect(h.applyWorldOp).toHaveBeenCalledWith(
        CreateTerminalOpTypeID,
        expect.any(Uint8Array),
        '',
      ),
    )
    const opData: unknown = h.applyWorldOp.mock.calls[0]?.[1]
    if (!(opData instanceof Uint8Array)) {
      throw new Error('expected terminal op bytes')
    }
    const op = CreateTerminalOp.fromBinary(opData)
    expect(op.objectKey).toBe('prod-ssh-terminal-1')
    expect(op.name).toBe('Prod SSH Terminal')
    expect(op.targetKind).toBe(TerminalTargetKind.SSH_HOST)
    expect(op.sshHostObjectKey).toBe('hosts/prod')
    expect(op.deviceObjectKey ?? '').toBe('')
    expect(op.devicePeerId ?? '').toBe('')
    expect(h.navigateToObjects).toHaveBeenCalledWith(['prod-ssh-terminal-1'])
  })

  it('disables Open Terminal in the browser when no SSH delegate exists', () => {
    h.isDesktop = false
    render(
      <SshHostViewer
        objectInfo={{
          info: {
            case: 'worldObjectInfo',
            value: {
              objectKey: 'hosts/prod',
              objectType: 'spacewave/ssh-host',
            },
          },
        }}
        worldState={{
          value: null,
          loading: false,
          error: null,
          retry: vi.fn(),
        }}
      />,
    )

    const btn = screen.getByRole('button', { name: /open terminal/i })
    expect(btn.getAttribute('aria-disabled')).toBe('true')
    expect(
      screen.getAllByText(
        /SSH terminals need the Spacewave desktop app or an online Device/i,
      ).length,
    ).toBeGreaterThan(0)
  })

  it('opens a delegated browser SSH terminal through an online ssh-client Device', async () => {
    h.isDesktop = false
    h.delegates = [
      {
        deviceObjectKey: 'devices/forge',
        devicePeerId: 'peer-forge',
        deviceLabel: 'Forge Box',
      },
    ]
    render(
      <SshHostViewer
        objectInfo={{
          info: {
            case: 'worldObjectInfo',
            value: {
              objectKey: 'hosts/prod',
              objectType: 'spacewave/ssh-host',
            },
          },
        }}
        worldState={{
          value: null,
          loading: false,
          error: null,
          retry: vi.fn(),
        }}
      />,
    )

    expect(screen.getByText('SSH connects through Forge Box.')).toBeTruthy()
    const btn = screen.getByRole('button', { name: /open terminal/i })
    expect(btn.getAttribute('aria-disabled')).not.toBe('true')

    fireEvent.click(btn)
    await waitFor(() =>
      expect(h.applyWorldOp).toHaveBeenCalledWith(
        CreateTerminalOpTypeID,
        expect.any(Uint8Array),
        '',
      ),
    )
    const opData: unknown = h.applyWorldOp.mock.calls[0]?.[1]
    if (!(opData instanceof Uint8Array)) {
      throw new Error('expected terminal op bytes')
    }
    const op = CreateTerminalOp.fromBinary(opData)
    expect(op.targetKind).toBe(TerminalTargetKind.SSH_HOST)
    expect(op.sshHostObjectKey).toBe('hosts/prod')
    expect(op.delegateDeviceObjectKey).toBe('devices/forge')
    expect(op.delegateDevicePeerId).toBe('peer-forge')
  })

  it('removes an SSH Host and deletes linked Secrets only when opted in', async () => {
    render(
      <SshHostViewer
        objectInfo={{
          info: {
            case: 'worldObjectInfo',
            value: {
              objectKey: 'hosts/prod',
              objectType: 'spacewave/ssh-host',
            },
          },
        }}
        worldState={{
          value: null,
          loading: false,
          error: null,
          retry: vi.fn(),
        }}
      />,
    )

    fireEvent.click(screen.getByRole('button', { name: /remove/i }))
    fireEvent.click(
      screen.getByLabelText(/Also delete 2 linked credential Secrets/i),
    )
    fireEvent.click(screen.getByRole('button', { name: /confirm remove/i }))

    await waitFor(() =>
      expect(h.deleteObject).toHaveBeenCalledWith('hosts/prod'),
    )
    expect(h.deleteObject).toHaveBeenCalledWith('secrets/ssh/prod-key')
    expect(h.deleteObject).toHaveBeenCalledWith('secrets/ssh/prod-passphrase')
  })

  it('gates Promote to Managed Device on host-key pins and previews the command', async () => {
    currentState = { ...defaultState(), hostKeyPins: [] }
    const { rerender } = render(
      <SshHostViewer
        objectInfo={{
          info: {
            case: 'worldObjectInfo',
            value: {
              objectKey: 'hosts/prod',
              objectType: 'spacewave/ssh-host',
            },
          },
        }}
        worldState={{
          value: null,
          loading: false,
          error: null,
          retry: vi.fn(),
        }}
      />,
    )
    expect(
      screen.getByText(/verify the SSH host key before promoting/i),
    ).toBeTruthy()
    expect(
      screen.queryByRole('button', { name: /run promotion in terminal/i }),
    ).toBeNull()

    currentState = defaultState()
    rerender(
      <SshHostViewer
        objectInfo={{
          info: {
            case: 'worldObjectInfo',
            value: {
              objectKey: 'hosts/prod',
              objectType: 'spacewave/ssh-host',
            },
          },
        }}
        worldState={{
          value: null,
          loading: false,
          error: null,
          retry: vi.fn(),
        }}
      />,
    )
    expect(
      screen.getByText(/spacewave device setup --label "Prod SSH"/),
    ).toBeTruthy()
    fireEvent.click(
      screen.getByRole('button', { name: /run promotion in terminal/i }),
    )
    await waitFor(() => expect(h.applyWorldOp).toHaveBeenCalled())
  })

  it('offers Retry when the stream ends without a host', () => {
    currentState = undefined
    render(
      <SshHostViewer
        objectInfo={{
          info: {
            case: 'worldObjectInfo',
            value: {
              objectKey: 'hosts/prod',
              objectType: 'spacewave/ssh-host',
            },
          },
        }}
        worldState={{
          value: null,
          loading: false,
          error: null,
          retry: vi.fn(),
        }}
      />,
    )

    expect(screen.getByText('The SSH Host returned no details.')).toBeDefined()
    fireEvent.click(screen.getByRole('button', { name: 'Retry' }))
    expect(h.streamRetry).toHaveBeenCalledTimes(1)
  })
})
