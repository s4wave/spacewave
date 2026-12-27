import { afterEach, describe, expect, it, vi } from 'vitest'
import { cleanup, fireEvent, render, screen } from '@testing-library/react'

import { StorageHealth } from './StorageHealth.js'

const mockUseStorageHealth = vi.hoisted(() => vi.fn())
const mocks = vi.hoisted(() => ({ isDesktop: false }))

vi.mock('@aptre/bldr', () => ({
  get isDesktop() {
    return mocks.isDesktop
  },
}))

vi.mock('./useStorageHealth.js', () => ({
  useStorageHealth: mockUseStorageHealth,
}))

const healthView = {
  providerLoading: false,
  providerSupported: true,
  providerBytes: 16n * 1024n * 1024n,
  blockCount: 42n,
  browserReadFailed: false,
  originUsageBytes: 32 * 1024 * 1024,
  originQuotaBytes: 256 * 1024 * 1024,
  protectionState: 'not-protected',
  sync: {
    summaryLabel: 'Sync idle',
    detailLabel: 'No active transfers.',
    error: false,
    loading: false,
    active: false,
    lastError: '',
    pendingUploadLabel: '0 B',
    pendingDownloadLabel: '0 B',
  },
  requestProtection: vi.fn(),
  safariCleanupRisk: true,
}

describe('StorageHealth', () => {
  afterEach(() => {
    cleanup()
    mocks.isDesktop = false
    healthView.requestProtection.mockClear()
  })

  it('groups readings by scope and keeps backup claims subordinate', () => {
    mockUseStorageHealth.mockReturnValue(healthView)
    const onOpenRecovery = vi.fn()
    const onLinkDevice = vi.fn()
    const onUseCloud = vi.fn()

    render(
      <StorageHealth
        mode="settings"
        onOpenRecovery={onOpenRecovery}
        onLinkDevice={onLinkDevice}
        onUseCloud={onUseCloud}
      />,
    )

    expect(screen.getByRole('heading', { name: 'This browser' })).toBeTruthy()
    expect(screen.getByRole('heading', { name: 'This device' })).toBeTruthy()
    expect(screen.getByRole('heading', { name: 'Sync' })).toBeTruthy()
    expect(screen.getByText('16 MiB')).toBeTruthy()
    expect(screen.getByText('Automatic cleanup protection')).toBeTruthy()
    fireEvent.click(screen.getByText('Storage recovery'))
    fireEvent.click(screen.getByText('Request protection'))
    fireEvent.click(screen.getByText('Link device'))
    fireEvent.click(screen.getByText('Cloud options'))
    expect(healthView.requestProtection).toHaveBeenCalledOnce()
    expect(onOpenRecovery).toHaveBeenCalledOnce()
    expect(onLinkDevice).toHaveBeenCalledOnce()
    expect(onUseCloud).toHaveBeenCalledOnce()
    expect(screen.queryByText(/install/i)).toBeNull()
  })

  it('presents a calm recovery view when no write failure is reported', () => {
    mockUseStorageHealth.mockReturnValue(healthView)

    render(
      <StorageHealth
        mode="recovery"
        onLinkDevice={() => {}}
        onUseCloud={() => {}}
      />,
    )

    expect(screen.getByText('Saving works')).toBeTruthy()
    expect(screen.queryByText('Spacewave cannot save reliably')).toBeNull()
    expect(screen.queryByRole('alert')).toBeNull()
    expect(screen.queryByText('Why these readings matter')).toBeNull()
    expect(screen.getByText('Request protection')).toBeTruthy()
    expect(screen.getByText('Make room after a failed save')).toBeTruthy()
    expect(screen.getByText('Export a backup')).toBeTruthy()
    expect(screen.queryByTestId('safari-storage-risk')).toBeNull()
  })

  it('hides the protection request once the browser protects storage', () => {
    mockUseStorageHealth.mockReturnValue({
      ...healthView,
      protectionState: 'protected',
    })

    render(
      <StorageHealth
        mode="settings"
        onLinkDevice={() => {}}
        onUseCloud={() => {}}
      />,
    )

    expect(screen.getByRole('heading', { name: 'This browser' })).toBeTruthy()
    expect(screen.getByText('On')).toBeTruthy()
    expect(screen.queryByText('Request protection')).toBeNull()
  })

  it('shows browser storage controls in the browser', () => {
    mockUseStorageHealth.mockReturnValue(healthView)

    render(
      <StorageHealth
        mode="settings"
        onLinkDevice={() => {}}
        onUseCloud={() => {}}
      />,
    )

    expect(screen.getByRole('heading', { name: 'This browser' })).toBeTruthy()
    expect(screen.getByText('Request protection')).toBeTruthy()
    expect(screen.getByText(/outside this browser\./)).toBeTruthy()
    expect(screen.queryByText(/outside this device\./)).toBeNull()
  })

  it('omits browser storage controls on desktop', () => {
    mocks.isDesktop = true
    mockUseStorageHealth.mockReturnValue(healthView)

    render(
      <StorageHealth
        mode="settings"
        onLinkDevice={() => {}}
        onUseCloud={() => {}}
      />,
    )

    expect(screen.queryByRole('heading', { name: 'This browser' })).toBeNull()
    expect(screen.queryByText('Automatic cleanup protection')).toBeNull()
    expect(screen.queryByTestId('safari-storage-risk')).toBeNull()
    expect(screen.queryByText('Request protection')).toBeNull()
    expect(screen.getByText(/outside this device\./)).toBeTruthy()
    expect(screen.queryByText(/outside this browser\./)).toBeNull()
    expect(screen.getByRole('heading', { name: 'This device' })).toBeTruthy()
  })

  it('says the browser is offline instead of idle', () => {
    mockUseStorageHealth.mockReturnValue(healthView)
    const onLine = vi.spyOn(navigator, 'onLine', 'get').mockReturnValue(false)

    render(
      <StorageHealth
        mode="settings"
        onLinkDevice={() => {}}
        onUseCloud={() => {}}
      />,
    )

    expect(screen.getByText('Offline')).toBeTruthy()
    expect(screen.queryByText('Idle')).toBeNull()
    onLine.mockRestore()
  })

  it('shows the copies a local account holds', () => {
    mockUseStorageHealth.mockReturnValue({
      ...healthView,
      sync: {
        ...healthView.sync,
        local: true,
        summaryLabel: 'Copy paused',
        detailLabel: 'Waiting for a linked Session.',
      },
    })

    render(
      <StorageHealth
        mode="settings"
        onLinkDevice={() => {}}
        onUseCloud={() => {}}
      />,
    )

    expect(screen.getByText('Copy paused')).toBeTruthy()
    expect(screen.getByText('Waiting for a linked Session.')).toBeTruthy()
  })

  it('uses failure copy only when the route carries a storage incident', () => {
    mockUseStorageHealth.mockReturnValue(healthView)

    render(
      <StorageHealth
        mode="recovery"
        storageIncident
        onLinkDevice={() => {}}
        onUseCloud={() => {}}
      />,
    )

    expect(screen.getByText('A recent save needs attention')).toBeTruthy()
    expect(screen.getByRole('alert')).toBeTruthy()
    expect(screen.queryByText('Saving works')).toBeNull()
  })
})
