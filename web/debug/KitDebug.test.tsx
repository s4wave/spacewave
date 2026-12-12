import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { describe, expect, it } from 'vitest'

import { Icon } from '@s4wave/ui'
import { KitDebug } from './KitDebug.js'

;(
  globalThis as unknown as { IS_REACT_ACT_ENVIRONMENT?: boolean }
).IS_REACT_ACT_ENVIRONMENT = true

describe('KitDebug and @s4wave/ui exports', () => {
  it('renders all exported kit primitives at full and narrow widths', async () => {
    const container = document.createElement('div')
    document.body.appendChild(container)
    const root = createRoot(container)
    try {
      await act(async () => {
        root.render(<KitDebug />)
      })
      expect(container.textContent).toContain('@s4wave/ui kit')
      expect(container.textContent).toContain('Ocean blue')
      expect(container.textContent).toContain('Open dialog')
      expect(container.textContent).toContain('Open popover')
      expect(container.textContent).toContain('Hover tooltip')
      expect(container.textContent).toContain('No items yet')
      expect(container.textContent).toContain('Could not sync changes')
      expect(container.textContent).toContain('Loading')

      // Switch to narrow 320 px preview container.
      const widthBtn = [...container.querySelectorAll('button')].find(
        (b) => b.textContent === 'Full width',
      )!
      await act(async () => {
        widthBtn.click()
      })
      expect(container.textContent).toContain('Narrow 320 px')
    } finally {
      await act(async () => root.unmount())
      container.remove()
    }
  })

  it('rejects unknown Icon names at compile time', () => {
    const valid = <Icon name="palette" />
    expect(valid).toBeTruthy()
    // @ts-expect-error unknown icon name must fail typecheck
    const invalid = <Icon name="not-a-real-icon" />
    expect(invalid).toBeTruthy()
  })
})
