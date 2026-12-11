import { Window } from 'happy-dom'
import { act, cleanup, fireEvent, render } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'

import {
  AppEnvironmentContext,
  createAppEnvironment,
  type AppEnvironment,
  type AppHistory,
} from '@s4wave/web/sdk/app/environment.js'

import { ShellHistoryButtons } from './ShellHistoryButtons.js'

if (typeof document === 'undefined') {
  const happyDomWindow = new Window({ url: 'http://localhost/' })
  Object.defineProperties(globalThis, {
    window: { value: happyDomWindow, configurable: true },
    document: { value: happyDomWindow.document, configurable: true },
    HTMLElement: { value: happyDomWindow.HTMLElement, configurable: true },
    Element: { value: happyDomWindow.Element, configurable: true },
    Node: { value: happyDomWindow.Node, configurable: true },
    Text: { value: happyDomWindow.Text, configurable: true },
    Event: { value: happyDomWindow.Event, configurable: true },
    MouseEvent: { value: happyDomWindow.MouseEvent, configurable: true },
  })
}

const runtime = vi.hoisted(() => ({ isDesktop: true }))
vi.mock('@aptre/bldr', () => ({
  get isDesktop() {
    return runtime.isDesktop
  },
}))

// historyEnvironment returns an environment whose history is a stack the test
// steps through, notifying subscribers as the window's events would.
function historyEnvironment() {
  const listeners = new Set<() => void>()
  const stack = { index: 0, length: 1 }
  const notify = () => listeners.forEach((l) => l())
  const history: AppHistory = {
    canGoBack: () => stack.index > 0,
    canGoForward: () => stack.index < stack.length - 1,
    back: vi.fn(() => {
      stack.index--
      notify()
    }),
    forward: vi.fn(() => {
      stack.index++
      notify()
    }),
  }
  const base = createAppEnvironment('test')
  const environment: AppEnvironment = {
    ...base,
    navigation: {
      ...base.navigation,
      history,
      subscribe: (listener) => {
        listeners.add(listener)
        return () => listeners.delete(listener)
      },
    },
  }
  const push = () => {
    stack.length = stack.index + 2
    stack.index++
    notify()
  }
  return { environment, history, push }
}

function renderWith(environment: AppEnvironment) {
  return render(
    <AppEnvironmentContext.Provider value={environment}>
      <ShellHistoryButtons />
    </AppEnvironmentContext.Provider>,
  )
}

describe('ShellHistoryButtons', () => {
  afterEach(() => {
    cleanup()
    runtime.isDesktop = true
  })

  it('walks back and forward through the history on desktop', () => {
    const { environment, history, push } = historyEnvironment()
    const view = renderWith(environment)
    const back = view.getByRole('button', { name: 'Back' })
    const forward = view.getByRole('button', { name: 'Forward' })
    expect(back.hasAttribute('disabled')).toBe(true)
    expect(forward.hasAttribute('disabled')).toBe(true)

    act(push)
    expect(back.hasAttribute('disabled')).toBe(false)

    fireEvent.click(back)
    expect(history.back).toHaveBeenCalledTimes(1)
    expect(back.hasAttribute('disabled')).toBe(true)
    expect(forward.hasAttribute('disabled')).toBe(false)

    fireEvent.click(forward)
    expect(history.forward).toHaveBeenCalledTimes(1)
    expect(forward.hasAttribute('disabled')).toBe(true)
  })

  it('renders nothing in the browser, which has its own buttons', () => {
    runtime.isDesktop = false
    const view = renderWith(historyEnvironment().environment)
    expect(view.queryByRole('group', { name: 'History' })).toBeNull()
  })

  it('renders nothing in an embedded app without window history', () => {
    const view = renderWith(createAppEnvironment('embedded'))
    expect(view.queryByRole('group', { name: 'History' })).toBeNull()
  })
})
