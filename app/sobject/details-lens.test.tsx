import { cleanup, fireEvent, render, screen } from '@testing-library/react'
import { afterEach, expect, it, vi } from 'vitest'

import {
  StateNamespaceProvider,
  useStateAtom,
  useStateNamespace,
} from '@s4wave/web/state/index.js'

import {
  DETAILS_LENS_KEY,
  DETAILS_NAMESPACE,
  spaceStateNamespace,
  useOpenSpaceSettings,
} from './details-lens.js'

const setOpenMenu = vi.fn()
const selectShellTab = vi.fn()
vi.mock('@s4wave/web/frame/bottom-bar-context.js', () => ({
  useBottomBarSetOpenMenu: () => setOpenMenu,
}))

vi.mock('@s4wave/app/shell-tab-context.js', () => ({
  useTabId: () => 'tab-1',
  useShellTabsIfPresent: () => ({ selectShellTab }),
}))

afterEach(cleanup)

function Lens() {
  const ns = useStateNamespace(DETAILS_NAMESPACE)
  const [lens] = useStateAtom(ns, DETAILS_LENS_KEY, 'objects')
  return <p>{lens}</p>
}

function OpenSettings() {
  return (
    <button type="button" onClick={useOpenSpaceSettings('space-1')}>
      Open
    </button>
  )
}

it('opens the settings of the Space below it and of no other', () => {
  render(
    <StateNamespaceProvider namespace={['tab']}>
      <OpenSettings />
      {['space-1', 'space-2'].map((id) => (
        <StateNamespaceProvider key={id} namespace={spaceStateNamespace(id)}>
          <Lens />
        </StateNamespaceProvider>
      ))}
    </StateNamespaceProvider>,
  )
  fireEvent.click(screen.getByText('Open'))
  expect(
    screen.getAllByText(/settings|objects/).map((e) => e.textContent),
  ).toEqual(['settings', 'objects'])
  expect(selectShellTab).toHaveBeenCalledWith('tab-1')
  expect(setOpenMenu).toHaveBeenCalledWith('sharedObject')
})
