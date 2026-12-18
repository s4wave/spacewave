import { SpaceMountingScreen } from '@s4wave/app/space/SpaceMountingScreen.js'
import {
  spaceMountDetailFromWorld,
  type SpaceMountStage,
} from '@s4wave/app/space/spaceMountStage.js'

// SpaceMountingFixture is one state of the Space mounting screen.
interface SpaceMountingFixture {
  label: string
  stage: SpaceMountStage
  detail: string
  back: boolean
  retry: boolean
}

const noop = () => {}

// fixtures lists each mount stage with the detail line the app shows there,
// a mount with no Back, and a slow mount whose Retry appears after five
// seconds. Detail lines come from the same helpers the routes call.
const fixtures: SpaceMountingFixture[] = [
  {
    label: 'Find: waiting for the session',
    stage: 'resolve',
    detail: spaceMountDetailFromWorld(false, false, false, false),
    back: true,
    retry: false,
  },
  {
    label: 'Open: storage',
    stage: 'mount',
    detail: 'Opening the space storage.',
    back: true,
    retry: false,
  },
  {
    label: 'Sync: reading changes',
    stage: 'sync',
    detail: spaceMountDetailFromWorld(true, true, false, false),
    back: true,
    retry: false,
  },
  {
    label: 'Show: finishing',
    stage: 'ready',
    detail: spaceMountDetailFromWorld(true, true, true, true),
    back: true,
    retry: false,
  },
  {
    label: 'Sync without Back',
    stage: 'sync',
    detail: spaceMountDetailFromWorld(true, true, true, false),
    back: false,
    retry: false,
  },
  {
    label: 'Slow: Retry after five seconds',
    stage: 'mount',
    detail: 'Opening the space storage.',
    back: true,
    retry: true,
  },
]

// SpaceMountingDebug renders the Space mounting screen in each stage as one
// contact sheet, each sample in a fixed pane so the floating Back stays
// inside it.
export function SpaceMountingDebug() {
  return (
    <main className="bg-background-primary text-foreground h-full w-full overflow-auto px-6 py-8">
      <h1 className="mb-1 text-sm font-medium">Opening a space</h1>
      <p className="text-foreground-alt/60 mb-6 text-xs">
        Demonstration data. Each sample is the shipped screen in one state.
      </p>
      <div className="flex flex-wrap items-start gap-6">
        {fixtures.map((f) => (
          <section key={f.label} aria-label={f.label} data-fixture={f.label}>
            <h2 className="text-foreground-alt/70 mb-2 text-xs">{f.label}</h2>
            <div className="border-foreground/6 relative flex h-140 w-180 max-w-full overflow-hidden rounded-lg border">
              <SpaceMountingScreen
                stage={f.stage}
                detail={f.detail}
                onBack={f.back ? noop : undefined}
                onRetry={f.retry ? noop : undefined}
              />
            </div>
          </section>
        ))}
      </div>
    </main>
  )
}
