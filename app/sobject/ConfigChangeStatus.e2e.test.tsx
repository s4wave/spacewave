import { expect, it, vi } from 'vitest'
import { page } from 'vitest/browser'
import { render } from 'vitest-browser-react'

import {
  SOConfigChangeType,
  type SOConfigChangeState,
} from '@s4wave/core/sobject/sobject.pb.js'

import { ConfigChangeStatus } from './ConfigChangeStatus.js'

// stuck is a member change whose attempts keep failing.
const stuck: SOConfigChangeState = {
  changeType: SOConfigChangeType.SO_CONFIG_CHANGE_TYPE_ADD_PARTICIPANT,
  state: {
    case: 'retrying',
    value: { error: 'unauthorized', failingSince: new Date() },
  },
}

it('shows a stuck sharing change with a retry that waits for its reply', async () => {
  let reply = () => {}
  const onRetry = vi.fn(
    () =>
      new Promise<void>((resolve) => {
        reply = resolve
      }),
  )
  const screen = await render(
    <ConfigChangeStatus change={stuck} showDetails={false} onRetry={onRetry} />,
  )

  // The person sees what is stuck, what waits on it and how to retry.
  await expect
    .element(page.getByText('Adding a member is not confirmed yet'))
    .toBeVisible()
  await expect
    .element(page.getByText(/It retries every few seconds\./))
    .toBeVisible()
  const retry = page.getByRole('button', { name: 'Retry now' })
  await expect.element(retry).toBeVisible()
  expect(document.body.textContent).not.toContain('unauthorized')

  // The text wraps inside narrow layouts and the action keeps its target.
  for (const width of [1280, 390, 280]) {
    await page.viewport(width, 800)
    const status = document.querySelector('[role="status"]')!
    expect(status.scrollWidth).toBeLessThanOrEqual(status.clientWidth)
    const box = retry.element().getBoundingClientRect()
    expect(box.height).toBeGreaterThanOrEqual(24)
    expect(box.right).toBeLessThanOrEqual(window.innerWidth)
  }

  // Retry stays disabled until the request returns.
  await retry.click()
  expect(onRetry).toHaveBeenCalledOnce()
  await expect.element(retry).toBeDisabled()
  reply()
  await expect.element(retry).toBeEnabled()

  // The error shows with technical details, and the status leaves once the
  // change is confirmed.
  await screen.rerender(
    <ConfigChangeStatus change={stuck} showDetails={true} onRetry={onRetry} />,
  )
  await expect.element(page.getByText('Last error: unauthorized')).toBeVisible()
  await screen.rerender(
    <ConfigChangeStatus
      change={undefined}
      showDetails={true}
      onRetry={onRetry}
    />,
  )
  await expect
    .element(page.getByText('Adding a member is not confirmed yet'))
    .not.toBeInTheDocument()
})
