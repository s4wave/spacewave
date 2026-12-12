import { cleanup, fireEvent, render, screen } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import { useSpacewaveAuth } from './useSpacewaveAuth.js'

const mockNavigate = vi.hoisted(() => vi.fn())
const mockNavigateToSession = vi.hoisted(() => vi.fn())
const mockSetSSOStartIntent = vi.hoisted(() => vi.fn())

vi.mock('@aptre/bldr', () => ({
  isDesktop: true,
}))

vi.mock('@aptre/bldr-sdk/hooks/useResource.js', () => ({
  useResource: vi.fn((resource) => {
    if (resource === 'root-resource') {
      return 'provider-resource'
    }
    if (resource === 'provider-resource') {
      return 'cloud-config-resource'
    }
    return null
  }),
  useResourceValue: vi.fn((resource) => {
    if (resource === 'root-resource') {
      return { lookupProvider: vi.fn() }
    }
    if (resource === 'cloud-config-resource') {
      return {
        ssoBaseUrl: 'https://account.spacewave.test/auth/sso',
        googleSsoEnabled: true,
        githubSsoEnabled: true,
      }
    }
    return null
  }),
}))

vi.mock('@s4wave/web/contexts/resource-contexts.js', () => ({
  RootContext: {
    useContext: () => 'root-resource',
  },
}))

vi.mock('@s4wave/web/router/router-context.js', () => ({
  useNavigate: () => mockNavigate,
  usePath: () => '/u/7/plan',
}))

vi.mock('@s4wave/sdk/provider/spacewave/spacewave.js', () => ({
  SpacewaveProvider: class {
    constructor(_resourceRef: unknown) {}

    getCloudProviderConfig = vi.fn()
  },
}))

vi.mock('./sso-start-intent.js', () => ({
  setSSOStartIntent: (provider: string, returnTo: string): void => {
    mockSetSSOStartIntent(provider, returnTo)
  },
}))

function HookHarness() {
  const auth = useSpacewaveAuth(mockNavigateToSession)
  return (
    <>
      <button
        type="button"
        onClick={() => void auth.handleContinueWithPasskey()}
      >
        passkey
      </button>
      <button
        type="button"
        onClick={() => void auth.handleSignInWithSSO('google')}
      >
        google-sso
      </button>
      <button
        type="button"
        onClick={() => void auth.handleSignInWithSSO('github')}
      >
        github-sso
      </button>
    </>
  )
}

describe('useSpacewaveAuth SSO', () => {
  beforeEach(() => {
    cleanup()
    mockNavigate.mockReset()
    mockNavigateToSession.mockReset()
    mockSetSSOStartIntent.mockReset()
  })

  afterEach(() => {
    vi.clearAllMocks()
  })

  it('navigates to the SSO wait page for Google', () => {
    render(<HookHarness />)
    fireEvent.click(screen.getByText('google-sso'))
    expect(mockSetSSOStartIntent).toHaveBeenCalledWith('google', '/u/7/plan')
    expect(mockNavigate).toHaveBeenCalledWith({ path: '/auth/sso/google' })
    expect(mockNavigateToSession).not.toHaveBeenCalled()
  })

  it('navigates to the SSO wait page for GitHub', () => {
    render(<HookHarness />)
    fireEvent.click(screen.getByText('github-sso'))
    expect(mockSetSSOStartIntent).toHaveBeenCalledWith('github', '/u/7/plan')
    expect(mockNavigate).toHaveBeenCalledWith({ path: '/auth/sso/github' })
    expect(mockNavigateToSession).not.toHaveBeenCalled()
  })

  it('navigates to the desktop passkey wait page', () => {
    render(<HookHarness />)
    fireEvent.click(screen.getByText('passkey'))
    expect(mockNavigate).toHaveBeenCalledWith({ path: '/auth/passkey/wait' })
    expect(mockNavigateToSession).not.toHaveBeenCalled()
  })
})
