import { useCallback, useState, type ReactNode } from 'react'

import { cn } from '@s4wave/web/style/utils.js'

import {
  BreadcrumbInspectorShell,
  type BreadcrumbInspectorShellProps,
} from '@s4wave/web/frame/BreadcrumbInspectorShell.js'
import {
  Tabs,
  TabsContent,
  TabsList,
  TabsTrigger,
} from '@s4wave/web/ui/tabs.js'

// InspectorShellProps are the shell props an Inspector draws its lenses in.
export type InspectorShellProps = Omit<
  BreadcrumbInspectorShellProps,
  'children' | 'tabs'
>

// InspectorLens is one view of the inspected thing, shown under its tab.
export interface InspectorLens<L extends string> {
  id: L
  label: string
  icon: ReactNode
  content: ReactNode
  // fill gives the lens the overlay's whole height, for content that
  // scrolls itself, such as a virtual list; other lenses scroll with the
  // overlay body.
  fill?: boolean
}

// InspectorLensTabsProps are the props of InspectorLensTabs.
export interface InspectorLensTabsProps<L extends string> {
  shell: InspectorShellProps
  // lenses lists the lenses in tab order.
  lenses: InspectorLens<L>[]
  // lens is the selected lens; it must be one of lenses.
  lens: L
  onLensChange: (lens: L) => void
}

// InspectorLensTabs switches an Inspector between its lenses, with the lens
// tabs in the shell's top bar. A lens mounts, and so starts its reads, when
// first selected, and stays mounted until the Inspector closes, so returning
// to it keeps its scroll, form input and loaded data.
export function InspectorLensTabs<L extends string>({
  shell,
  lenses,
  lens,
  onLensChange,
}: InspectorLensTabsProps<L>) {
  const [visited, setVisited] = useState<ReadonlySet<L>>(() => new Set([lens]))
  if (!visited.has(lens)) {
    // A lens selected from outside, such as a restored choice, mounts too.
    setVisited(new Set([...visited, lens]))
  }

  const handleLensChange = useCallback(
    (next: string) => onLensChange(next as L),
    [onLensChange],
  )

  const tabs = (
    <TabsList variant="bar" aria-label="Inspector lenses">
      {lenses.map((tab) => (
        <TabsTrigger
          key={tab.id}
          value={tab.id}
          aria-label={tab.label}
          title={tab.label}
          variant="bar"
        >
          {tab.icon}
          <span className="hidden @lg:inline">{tab.label}</span>
        </TabsTrigger>
      ))}
    </TabsList>
  )

  return (
    <Tabs
      value={lens}
      onValueChange={handleLensChange}
      variant="bar"
      className="h-full w-full"
    >
      <BreadcrumbInspectorShell
        {...shell}
        tabs={tabs}
        bodyClassName={cn(
          shell.bodyClassName,
          lenses.find((tab) => tab.id === lens)?.fill && 'flex h-full flex-col',
        )}
      >
        {lenses.map((tab) =>
          visited.has(tab.id) ? (
            <TabsContent
              key={tab.id}
              value={tab.id}
              forceMount
              className={cn(
                'data-[state=inactive]:hidden',
                tab.fill && 'flex min-h-0 flex-1 flex-col',
              )}
            >
              {tab.content}
            </TabsContent>
          ) : null,
        )}
      </BreadcrumbInspectorShell>
    </Tabs>
  )
}
