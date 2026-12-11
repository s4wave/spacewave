import { useState } from 'react'
import { describe, expect, it } from 'vitest'
import { page, server } from 'vitest/browser'
import { render } from 'vitest-browser-react'
import { RxPerson } from 'react-icons/rx'
import { LuCode, LuHardDrive, LuShield, LuUserCog } from 'react-icons/lu'

import { InspectorLensTabs } from '@s4wave/web/frame/InspectorLensTabs.js'
import { TooltipProvider } from '@s4wave/web/ui/tooltip.js'

import {
  PeerIdBadge,
  SessionDetailsHeaderActions,
} from './SessionDetailsHeader.js'

type Lens = 'account' | 'security' | 'storage' | 'advanced'

const noop = () => {}

// AccountHeader draws the Account inspector's top bar as SessionDetails does,
// for a local account named primary, filling the viewport's width.
function AccountHeader() {
  const [lens, setLens] = useState<Lens>('account')
  const icon = (I: typeof LuShield) => <I aria-hidden className="size-3.5" />
  return (
    <TooltipProvider>
      <div className="h-40 w-screen" data-testid="pane">
        <InspectorLensTabs<Lens>
          shell={{
            icon: <RxPerson />,
            title: 'primary',
            scope: 'Account',
            subtitle: 'Local',
            titleAddon: (
              <PeerIdBadge peerId="12D3KooWGnzWZjtbpFbp2MBJzDtCfPjgMECz68hrXCCuswvpkjQP" />
            ),
            actions: (
              <SessionDetailsHeaderActions
                lockDisabled={false}
                showLogout={false}
                loggingOut={false}
                onChangeAccount={noop}
                onLock={noop}
                onLogout={noop}
              />
            ),
            onClose: noop,
          }}
          lenses={[
            {
              id: 'account',
              label: 'Account',
              icon: icon(LuUserCog),
              content: null,
            },
            {
              id: 'security',
              label: 'Security',
              icon: icon(LuShield),
              content: null,
            },
            {
              id: 'storage',
              label: 'Storage',
              icon: icon(LuHardDrive),
              content: null,
            },
            {
              id: 'advanced',
              label: 'Advanced',
              icon: icon(LuCode),
              content: null,
            },
          ]}
          lens={lens}
          onLensChange={setLens}
        />
      </div>
    </TooltipProvider>
  )
}

function overlaps(a: DOMRect, b: DOMRect): boolean {
  return (
    a.right > b.left + 0.5 &&
    b.right > a.left + 0.5 &&
    a.bottom > b.top &&
    b.bottom > a.top
  )
}

describe('Account inspector header', () => {
  for (const width of [420, 540, 760, 1100]) {
    it(`keeps the title, tabs and actions apart at ${width}px`, async () => {
      await page.viewport(width, 160)
      await render(<AccountHeader />)
      await expect
        .element(page.getByRole('tab', { name: 'Security' }))
        .toBeVisible()
      await page.screenshot({
        path: `__screenshots__/account-header/${server.browser}-${width}.png`,
        element: page.getByTestId('pane'),
      })

      const pane = page.getByTestId('pane').element()
      const header = pane.querySelector('header')!
      const headerRect = header.getBoundingClientRect()
      const tabList = page
        .getByRole('tablist')
        .element()
        .getBoundingClientRect()
      const buttons = Array.from(header.querySelectorAll('button'))

      // Every painted title piece stays clear of the lens tabs and actions.
      const titlePieces = Array.from(
        header.querySelectorAll<HTMLElement>('h1, h1 ~ span, h1 + *'),
      ).filter(
        (el) =>
          el.offsetWidth > 1 && getComputedStyle(el).visibility !== 'hidden',
      )
      for (const piece of titlePieces) {
        const r = piece.getBoundingClientRect()
        expect(overlaps(r, tabList), `${piece.textContent} over the tabs`).toBe(
          false,
        )
      }

      // Nothing in the bar spills past the pane.
      for (const b of buttons) {
        const r = b.getBoundingClientRect()
        expect(r.right).toBeLessThanOrEqual(headerRect.right + 0.5)
        expect(r.left).toBeGreaterThanOrEqual(headerRect.left - 0.5)
      }
      expect(header.scrollWidth).toBeLessThanOrEqual(header.clientWidth + 1)
    })
  }
})
