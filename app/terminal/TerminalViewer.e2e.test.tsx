import { afterEach, describe, expect, it, vi } from 'vitest'
import { page } from 'vitest/browser'
import { cleanup, render } from 'vitest-browser-react'

import '@s4wave/web/style/app.css'

import {
  TerminalFrameKind,
  TerminalSessionState,
  TerminalTargetKind,
  type TerminalFrame,
} from '@s4wave/sdk/terminal/terminal.pb.js'
import { TerminalSshTrustPanel } from './TerminalSshTrustPanel.js'
import { TerminalView } from './TerminalView.js'

// challenge is a first-connect host key, with an RSA public key long enough
// to wrap several times in a phone-width pane.
const challenge: TerminalFrame = {
  kind: TerminalFrameKind.SSH_HOST_KEY_TRUST_CHALLENGE,
  sshTrustHost: 'a-very-long-build-host-name-without-break-points.internal',
  sshTrustAlgorithm: 'ssh-rsa',
  sshTrustSha256Fingerprint:
    'SHA256:nThbg6kXUpJWGl7E1IGOCspRomTxdCARLviKw6E5SY8',
  sshTrustPublicKey: 'ssh-rsa ' + 'AAAAB3NzaC1yc2EAAAADAQABAAABAQ'.repeat(12),
}

// expectNoOverflow checks that nothing inside root passes its right edge and
// that no element scrolls sideways. A truncation that clips its text on
// purpose, with an ellipsis or hidden overflow, is not a scroll.
function expectNoOverflow(root: HTMLElement) {
  const edge = root.getBoundingClientRect().right
  const over = [...root.querySelectorAll<HTMLElement>('*')]
    .filter((el) => el.getBoundingClientRect().right > edge + 1)
    .map((el) => `<${el.tagName}> ${(el.textContent ?? '').slice(0, 40)}`)
  expect(over).toEqual([])
  const sideways = [...root.querySelectorAll<HTMLElement>('*')]
    .filter((el) => {
      const style = getComputedStyle(el)
      const clipped =
        style.textOverflow === 'ellipsis' ||
        style.overflowX === 'hidden' ||
        style.overflowX === 'clip'
      return !clipped && el.scrollWidth - el.clientWidth > 1
    })
    .map(
      (el) =>
        `<${el.tagName} class="${el.className}"> ${el.scrollWidth}/${el.clientWidth}`,
    )
  expect(sideways).toEqual([])
}

describe('TerminalSshTrustPanel browser SSH trust', () => {
  afterEach(async () => {
    await cleanup()
    vi.clearAllMocks()
  })

  it('accepts first-connect SSH host-key trust in Chromium', async () => {
    const onRespond = vi.fn<(accepted: boolean) => void>()

    await render(
      <TerminalSshTrustPanel
        challenge={{
          kind: TerminalFrameKind.SSH_HOST_KEY_TRUST_CHALLENGE,
          sshTrustHost: 'prod.internal',
          sshTrustAlgorithm: 'ssh-ed25519',
          sshTrustSha256Fingerprint: 'SHA256:abc123',
          sshTrustPublicKey: 'ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAID',
        }}
        onRespond={onRespond}
      />,
    )

    await expect
      .element(page.getByRole('dialog', { name: 'Confirm the SSH host' }))
      .toBeInTheDocument()
    await expect
      .element(page.getByText(/first time this terminal connects/))
      .toBeInTheDocument()
    await expect
      .element(page.getByText('prod.internal', { exact: true }))
      .toBeInTheDocument()
    await expect
      .element(page.getByText('ssh-ed25519', { exact: true }))
      .toBeInTheDocument()
    await expect.element(page.getByText('SHA256:abc123')).toBeInTheDocument()
    await expect
      .element(page.getByText('ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAID'))
      .toBeInTheDocument()

    await page.getByRole('button', { name: 'Trust and connect' }).click()

    expect(onRespond).toHaveBeenCalledWith(true)
  })
})

describe('Terminal viewer at 360px', () => {
  afterEach(cleanup)

  it('wraps the bar, trust panel and its presses without overflow', async () => {
    // Render an SSH session with a long name and key, asking to trust a long
    // host key, in a phone-width pane.
    await page.viewport(360, 640)
    const onRespond = vi.fn<(accepted: boolean) => void>()
    const screen = await render(
      <div className="viewer-pane bg-background-primary h-160 w-90">
        <TerminalView
          view={{
            body: 'screen',
            session: {
              name: 'Production build host terminal with a long name',
              sshHostObjectKey:
                'ssh-host/a-very-long-ssh-host-object-key-without-break-points',
              targetKind: TerminalTargetKind.SSH_HOST,
              state: TerminalSessionState.CONNECTING,
            },
          }}
        >
          <TerminalSshTrustPanel challenge={challenge} onRespond={onRespond} />
          <div className="bg-background-dark min-h-0 flex-1" />
        </TerminalView>
      </div>,
    )

    // The bar shows the plain state, and the panel its presses and key.
    await expect.element(page.getByText('Connecting')).toBeInTheDocument()
    await expect
      .element(page.getByRole('button', { name: 'Trust and connect' }))
      .toBeVisible()
    await expect
      .element(page.getByRole('button', { name: "Don't connect" }))
      .toBeVisible()
    await expect
      .element(page.getByText(challenge.sshTrustSha256Fingerprint ?? ''))
      .toBeVisible()

    // Nothing passes the pane edge or scrolls sideways.
    const root = screen.container.firstElementChild as HTMLElement
    expectNoOverflow(root)
    await page.screenshot({
      path: '__screenshots__/terminal/narrow-360-trust.png',
    })

    // Refusing the key still answers the challenge.
    await page.getByRole('button', { name: "Don't connect" }).click()
    expect(onRespond).toHaveBeenCalledWith(false)
  })
})
