import { afterEach, describe, expect, it } from 'vitest'
import { page } from 'vitest/browser'
import { cleanup, render } from 'vitest-browser-react'

import '@s4wave/web/style/app.css'

import { AlarmState, type Alarm } from '@s4wave/sdk/alarm/alarm.pb.js'

import { AlarmChips } from './AlarmStrip.js'
import { AlarmView } from './AlarmView.js'

// at is a time today at hh:mm local.
function at(hh: number, mm: number): bigint {
  const d = new Date()
  d.setHours(hh, mm, 0, 0)
  return BigInt(d.getTime())
}

const nowMs = Number(at(14, 9))

const base: Alarm = {
  title: 'Forge down',
  summary: 'forge:9100 has not answered a scrape.',
  holdMs: 120_000n,
  options: [
    {
      label: 'Restart node_exporter on forge',
      description: 'systemctl restart prometheus-node-exporter',
      recommended: false,
    },
    {
      label: 'Check that forge is up',
      description: 'Open the forge Device and look at its status.',
      recommended: true,
    },
  ],
}

// states are the Alarm viewer states of the sheet, by capture name.
const states: [
  string,
  Alarm,
  { canAcknowledge?: boolean; ackError?: string },
][] = [
  ['clear-never-fired', { ...base, state: AlarmState.CLEAR }, {}],
  [
    'clear-after-episode',
    { ...base, state: AlarmState.CLEAR, clearedMs: at(14, 2) },
    {},
  ],
  ['holding', { ...base, state: AlarmState.HOLDING, sinceMs: at(14, 8) }, {}],
  [
    'firing-writer',
    { ...base, state: AlarmState.FIRING, firedMs: at(14, 5) },
    { canAcknowledge: true },
  ],
  [
    'firing-reader',
    { ...base, state: AlarmState.FIRING, firedMs: at(14, 5) },
    {},
  ],
  [
    'acknowledged',
    {
      ...base,
      state: AlarmState.ACKNOWLEDGED,
      firedMs: at(14, 5),
      acknowledgedBy: 'peer-cjs',
      acknowledgedMs: at(14, 7),
    },
    {},
  ],
  [
    'error',
    {
      ...base,
      state: AlarmState.FIRING,
      firedMs: at(14, 5),
      error: 'function/pure forge-down: budget exceeded',
    },
    {},
  ],
  [
    'ack-failed',
    { ...base, state: AlarmState.FIRING, firedMs: at(14, 5) },
    {
      canAcknowledge: true,
      ackError: 'Could not acknowledge this Alarm: world op rejected.',
    },
  ],
  [
    'ack-after-clear',
    { ...base, state: AlarmState.CLEAR, clearedMs: at(14, 8) },
    {
      canAcknowledge: true,
      ackError:
        'This Alarm stopped firing before your acknowledgement was saved, so there is nothing to acknowledge.',
    },
  ],
]

describe('Alarm states', () => {
  afterEach(() => {
    void cleanup()
  })

  it('captures each Alarm viewer state', async () => {
    // Render each state in a pane and capture it.
    await page.viewport(720, 420)
    for (const [name, alarm, opts] of states) {
      const screen = await render(
        <div className="h-105 w-180">
          <AlarmView
            alarm={alarm}
            nowMs={nowMs}
            who={(p) => (p === 'peer-cjs' ? 'cjs' : p)}
            canAcknowledge={opts.canAcknowledge ?? false}
            saving={false}
            ackError={opts.ackError ?? null}
            onAcknowledge={() => {}}
          />
        </div>,
      )
      await expect.element(page.getByText('Forge down')).toBeVisible()
      await page.screenshot({ path: `__screenshots__/alarm/${name}.png` })
      await screen.unmount()
    }
  })

  it('draws failures as notices in plain words', async () => {
    // A failed check reads as a warning notice with the error's own words.
    await page.viewport(720, 420)
    const firing = { ...base, state: AlarmState.FIRING, firedMs: at(14, 5) }
    let screen = await render(
      <AlarmView
        alarm={{ ...firing, error: 'budget exceeded.' }}
        nowMs={nowMs}
        who={String}
        canAcknowledge={false}
        saving={false}
        ackError={null}
        onAcknowledge={() => {}}
      />,
    )
    const check = page.getByTestId('alarm-check-failed')
    await expect.element(check).toHaveAttribute('data-tone', 'warning')
    await expect
      .element(check)
      .toHaveTextContent(
        "Could not check this Alarm's condition, so its state may be out of date: budget exceeded.",
      )
    await expect.element(page.getByText(/watch/i)).not.toBeInTheDocument()
    await expect
      .element(page.getByRole('heading', { name: /What you can do/ }))
      .toBeVisible()
    await screen.unmount()

    // A failed acknowledgement is an alert notice and the press offers to
    // try again.
    screen = await render(
      <AlarmView
        alarm={firing}
        nowMs={nowMs}
        who={String}
        canAcknowledge
        saving={false}
        ackError="Could not acknowledge this Alarm: denied."
        onAcknowledge={() => {}}
      />,
    )
    await expect
      .element(page.getByTestId('alarm-ack-failed'))
      .toHaveAttribute('role', 'alert')
    await expect
      .element(page.getByRole('button', { name: 'Try again' }))
      .toBeVisible()
    await screen.unmount()
  })

  it('wraps without overflow in a 360px pane', async () => {
    // Render the busiest states at a phone width and check nothing scrolls
    // sideways.
    await page.viewport(360, 640)
    const busy: Alarm = {
      ...base,
      title: 'Forge node exporter has not answered a scrape in a long while',
      state: AlarmState.FIRING,
      firedMs: at(14, 5),
      error:
        'function/pure forge-down-with-a-very-long-identifier: budget exceeded',
      options: [
        {
          label:
            'Restart prometheus-node-exporter.service on forge-primary-host',
          description:
            'systemctl restart prometheus-node-exporter.service --no-block',
          recommended: true,
        },
      ],
    }
    const screen = await render(
      <div className="bg-background-primary h-160 w-90">
        <AlarmChips
          alarms={[{ key: 'a', alarm: busy }]}
          nowMs={nowMs}
          onOpen={() => {}}
        />
        <AlarmView
          alarm={busy}
          nowMs={nowMs}
          who={String}
          canAcknowledge
          saving={false}
          ackError="Could not acknowledge this Alarm: world op rejected."
          onAcknowledge={() => {}}
        />
      </div>,
    )
    await expect.element(page.getByText('Recommended')).toBeVisible()
    const root = screen.container.firstElementChild as HTMLElement
    const edge = root.getBoundingClientRect().right
    const over = [...root.querySelectorAll<HTMLElement>('*')]
      .filter((el) => el.getBoundingClientRect().right > edge + 1)
      .map((el) => `<${el.tagName}> ${(el.textContent ?? '').slice(0, 40)}`)
    expect(over).toEqual([])
    for (const el of root.querySelectorAll<HTMLElement>('*')) {
      // A scrolling body never scrolls sideways.
      expect(el.scrollWidth - el.clientWidth).toBeLessThanOrEqual(
        getComputedStyle(el).textOverflow === 'ellipsis' ? Infinity : 1,
      )
    }
    await page.screenshot({ path: '__screenshots__/alarm/narrow-360.png' })
    await screen.unmount()
  })

  it('captures the Dashboard strip', async () => {
    // Render one chip, then several in sound order, above a panel area.
    await page.viewport(720, 160)
    const firing = { ...base, state: AlarmState.FIRING, firedMs: at(14, 5) }
    const sets: [string, { key: string; alarm: Alarm }[]][] = [
      ['strip-one', [{ key: 'a', alarm: firing }]],
      [
        'strip-several',
        [
          { key: 'a', alarm: firing },
          {
            key: 'b',
            alarm: {
              ...base,
              title: 'Thumper disk 90%',
              state: AlarmState.ACKNOWLEDGED,
              firedMs: at(13, 40),
            },
          },
          {
            key: 'c',
            alarm: {
              ...base,
              title: 'Scrape slow',
              state: AlarmState.HOLDING,
              sinceMs: at(14, 8),
            },
          },
        ],
      ],
    ]
    for (const [name, alarms] of sets) {
      const screen = await render(
        <div className="bg-background-primary h-40 w-180">
          <AlarmChips alarms={alarms} nowMs={nowMs} onOpen={() => {}} />
          <div className="text-foreground-alt p-4 text-xs">Panels</div>
        </div>,
      )
      await expect.element(page.getByText('Forge down')).toBeVisible()
      await page.screenshot({ path: `__screenshots__/alarm/${name}.png` })
      await screen.unmount()
    }
  })
})
