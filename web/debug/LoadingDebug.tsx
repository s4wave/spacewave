import type { ReactNode } from 'react'

import { ViewerStatus } from '@s4wave/web/object/ViewerStatus.js'
import { LoadingCard } from '@s4wave/web/ui/loading/LoadingCard.js'
import { LoadingInline } from '@s4wave/web/ui/loading/LoadingInline.js'
import { ProgressBar } from '@s4wave/web/ui/loading/ProgressBar.js'
import { Spinner } from '@s4wave/web/ui/loading/Spinner.js'
import type { LoadingView } from '@s4wave/web/ui/loading/types.js'

const noop = () => {}

// cards lists a LoadingCard view for each of the four loading states, with
// progress known, unknown and measured as transfer rates.
const cards: { label: string; view: LoadingView }[] = [
  {
    label: 'Loading: nothing measured yet',
    view: {
      state: 'loading',
      title: 'Mounting space',
      detail: 'Reading the shared object',
    },
  },
  {
    label: 'Active: progress known',
    view: {
      state: 'active',
      title: 'Syncing files',
      detail: '12 of 40 packs',
      progress: 0.42,
    },
  },
  {
    label: 'Active: progress unknown',
    view: {
      state: 'active',
      title: 'Opening the Space',
      detail: 'Waiting for the first block',
      progressIndeterminate: true,
    },
  },
  {
    label: 'Active: transfer rates',
    view: {
      state: 'active',
      title: 'Syncing with cloud',
      detail: 'Transferring',
      rate: { up: '1.2 MB/s', down: '380 KB/s' },
      lastActivity: 'Last activity 2s ago',
    },
  },
  {
    label: 'Synced',
    view: {
      state: 'synced',
      title: 'Up to date',
      detail: 'Everything is on this device',
    },
  },
  {
    label: 'Error: retry and cancel offered',
    view: {
      state: 'error',
      title: 'Could not sync',
      detail: 'The Space did not answer',
      error: 'rpc stream closed: connection reset by peer',
      onRetry: noop,
      onCancel: noop,
    },
  },
]

// Fixture is one labelled sample on the contact sheet.
function Fixture({
  label,
  className,
  children,
}: {
  label: string
  className?: string
  children: ReactNode
}) {
  return (
    <section aria-label={label} className={className ?? 'w-full max-w-md'}>
      <h3 className="text-foreground-alt/70 mb-2 text-xs">{label}</h3>
      {children}
    </section>
  )
}

// Group is one titled row of fixtures.
function Group({ title, children }: { title: string; children: ReactNode }) {
  return (
    <div className="mb-8">
      <h2 className="text-foreground mb-3 text-xs font-medium">{title}</h2>
      <div className="flex flex-wrap items-start gap-6">{children}</div>
    </div>
  )
}

// LoadingDebug renders the loading primitives the app ships, in each state,
// as one contact sheet: the status card, a pane waiting on its record, the
// one-line loader, the progress bar and the spinner.
export function LoadingDebug() {
  return (
    <main className="bg-background-primary text-foreground h-full w-full overflow-auto px-6 py-8">
      <h1 className="mb-1 text-sm font-medium">Loading states</h1>
      <p className="text-foreground-alt/60 mb-6 text-xs">
        Demonstration data. Each sample is a shipped primitive in one state.
      </p>

      <Group title="Loading card">
        {cards.map((c) => (
          <Fixture key={c.label} label={c.label}>
            <LoadingCard view={c.view} />
          </Fixture>
        ))}
      </Group>

      <Group title="Pane waiting on its record">
        <Fixture label="Wide pane" className="w-full">
          <div className="border-foreground/6 viewer-pane flex h-56 flex-col overflow-hidden rounded-lg border">
            <ViewerStatus state="waiting" what="the notebook" />
          </div>
        </Fixture>
        <Fixture label="Narrow pane" className="w-72 max-w-full">
          <div className="border-foreground/6 viewer-pane flex h-56 flex-col overflow-hidden rounded-lg border">
            <ViewerStatus state="waiting" what="the notebook" />
          </div>
        </Fixture>
      </Group>

      <Group title="One-line loader">
        <Fixture label="Muted, in a row" className="w-56">
          <LoadingInline label="Reading plugins" tone="muted" />
        </Fixture>
        <Fixture label="Brand" className="w-56">
          <LoadingInline label="Syncing" tone="brand" />
        </Fixture>
        <Fixture label="Subtle" className="w-56">
          <LoadingInline label="Checking upload" tone="subtle" />
        </Fixture>
        <Fixture label="Destructive" className="w-56">
          <LoadingInline label="Deleting" tone="destructive" />
        </Fixture>
      </Group>

      <Group title="Progress bar">
        <Fixture label="Not started" className="w-72 max-w-full">
          <ProgressBar value={0} />
        </Fixture>
        <Fixture label="Part way" className="w-72 max-w-full">
          <ProgressBar value={42} />
        </Fixture>
        <Fixture label="Part way, with a rate" className="w-72 max-w-full">
          <ProgressBar value={68} rate="1.2 MB/s" />
        </Fixture>
        <Fixture label="Progress unknown" className="w-72 max-w-full">
          <ProgressBar indeterminate />
        </Fixture>
      </Group>

      <Group title="Spinner">
        {(['sm', 'md', 'lg', 'xl'] as const).map((size) => (
          <Fixture key={size} label={`Size ${size}`} className="w-24">
            <Spinner size={size} variant="brand" />
          </Fixture>
        ))}
        {(['muted', 'foreground', 'success', 'destructive'] as const).map(
          (variant) => (
            <Fixture key={variant} label={variant} className="w-24">
              <Spinner variant={variant} />
            </Fixture>
          ),
        )}
      </Group>
    </main>
  )
}
