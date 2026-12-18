import { useState } from 'react'

import {
  SpaceMounting,
  SpaceMountingHost,
} from '@s4wave/app/space/mounting/SpaceMounting.js'

const noop = () => {}

// sampleRows is demonstration Space content for the exit to open onto.
const sampleRows = [
  'drivetrain.md',
  'build pass 1',
  'sensors/',
  'wiring.canvas',
]

// SpaceMountingDebug renders the Space loading screen two ways: held, as the
// standalone field, and inside a SpaceMountingHost whose load the buttons
// finish and restart, so the Iris exit plays onto sample content as it does
// on a real Space route.
export function SpaceMountingDebug() {
  const [loading, setLoading] = useState(true)
  return (
    <main className="bg-background-primary text-foreground h-full w-full overflow-auto px-6 py-8">
      <h1 className="mb-1 text-sm font-medium">Opening a space</h1>
      <p className="text-foreground-alt/60 mb-6 text-xs">
        Demonstration data. Each sample is the shipped screen.
      </p>
      <div className="flex flex-wrap items-start gap-6">
        <section aria-label="Loading" data-fixture="Loading">
          <h2 className="text-foreground-alt/70 mb-2 text-xs">Loading</h2>
          <div className="border-foreground/6 relative flex h-140 w-180 max-w-full overflow-hidden rounded-lg border">
            <SpaceMounting onBack={noop} />
          </div>
        </section>
        <section aria-label="Exit" data-fixture="Exit">
          <div className="mb-2 flex items-center gap-3">
            <h2 className="text-foreground-alt/70 text-xs">Exit</h2>
            <button
              type="button"
              className="text-foreground-alt hover:text-brand h-6 text-xs transition-colors"
              onClick={() => setLoading((v) => !v)}
            >
              {loading ? 'Finish loading' : 'Load again'}
            </button>
          </div>
          <div className="border-foreground/6 relative flex h-140 w-180 max-w-full overflow-hidden rounded-lg border">
            <SpaceMountingHost>
              {loading ? (
                <SpaceMounting onBack={noop} />
              ) : (
                <div className="flex w-full flex-col px-8 py-7">
                  <h3 className="mb-4 text-lg font-semibold">Robotics notes</h3>
                  {sampleRows.map((row) => (
                    <div
                      key={row}
                      className="border-foreground/4 flex h-9 items-center gap-2.5 border-b text-sm"
                    >
                      <span className="bg-foreground/8 size-3.5 rounded-sm" />
                      {row}
                    </div>
                  ))}
                </div>
              )}
            </SpaceMountingHost>
          </div>
        </section>
      </div>
    </main>
  )
}
