import { useState } from 'react'
import { describe, expect, it } from 'vitest'
import { page, server } from 'vitest/browser'
import { render } from 'vitest-browser-react'

import { BottomBarItem } from './bottom-bar-item.js'
import { BottomBarLevel } from './bottom-bar-level.js'
import { BottomBarRoot } from './bottom-bar-root.js'
import { ViewerFrame } from './ViewerFrame.js'

function levelButton(label: string) {
  return function LevelButton(selected: boolean, onClick: () => void) {
    return (
      <BottomBarItem selected={selected} onClick={onClick}>
        {label}
      </BottomBarItem>
    )
  }
}

const accountButton = levelButton('Account')
const spaceButton = levelButton('Space')
const fileButton = levelButton('file.md')

// accountRoute puts the view below the account level, so the account level
// has a return action.
const accountRoute = {
  levelPath: '/u/1',
  currentPath: '/u/1/so/space',
  navigate: () => {},
}

// Breadcrumbs nests three levels. Only the first has a return action, so the
// bar draws one clickable separator and one static separator.
function Breadcrumbs() {
  const [openMenu, setOpenMenu] = useState('')
  return (
    <div className="flex h-40 w-225 flex-col" data-testid="frame">
      <BottomBarRoot openMenu={openMenu} setOpenMenu={setOpenMenu}>
        <BottomBarLevel
          id="account"
          button={accountButton}
          route={accountRoute}
        >
          <BottomBarLevel id="space" button={spaceButton}>
            <BottomBarLevel id="file" button={fileButton}>
              <ViewerFrame>
                <div>file.md</div>
              </ViewerFrame>
            </BottomBarLevel>
          </BottomBarLevel>
        </BottomBarLevel>
      </BottomBarRoot>
    </div>
  )
}

function rectOf(name: string) {
  return page
    .getByRole('button', { name, exact: true })
    .element()
    .getBoundingClientRect()
}

describe('bottom bar breadcrumb separators', () => {
  it('spaces every separator the same', async () => {
    await render(<Breadcrumbs />)
    await expect
      .element(page.getByRole('button', { name: 'file.md', exact: true }))
      .toBeVisible()

    await page.screenshot({
      path: `__screenshots__/breadcrumb-separator/${server.browser}.png`,
      element: page.getByTestId('frame'),
    })

    const frame = page.getByTestId('frame').element()
    const chevrons = Array.from(
      frame.querySelectorAll<SVGElement>('[data-breadcrumb-separator] svg'),
    )
    expect(chevrons).toHaveLength(2)

    const items = ['Account', 'Space', 'file.md'].map(rectOf)
    const gaps = chevrons.map((svg, i) => {
      const chevron = svg.getBoundingClientRect()
      const box = svg.closest('[data-breadcrumb-separator]')!
      return {
        before: Math.round(chevron.left - items[i].right),
        after: Math.round(items[i + 1].left - chevron.right),
        chevronWidth: chevron.width,
        background: getComputedStyle(box).backgroundColor,
        opacity: getComputedStyle(svg).opacity,
      }
    })

    expect(gaps[0].before).toBe(gaps[0].after)
    expect(gaps[1]).toEqual(gaps[0])
  })
})
