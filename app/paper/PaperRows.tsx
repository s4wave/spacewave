import type { ReactNode } from 'react'

import { ViewerSectionHeading } from '@s4wave/web/object/ViewerNotice.js'
import { StatusChip } from '@s4wave/web/ui/table/Table.js'

import type { PaperChip } from './paper-path.js'

/** PaperRow is a document or a Device with its state. */
export interface PaperRow {
  key: string
  title: string
  note?: string
  chip: PaperChip
}

/** PaperRowsProps configures a PaperRows. */
interface PaperRowsProps {
  heading: string
  icon: ReactNode
  rows: PaperRow[]
  // empty stands in for the rows when there are none.
  empty?: ReactNode
}

/**
 * PaperRows is a section of rows that read from a name to its state. A note
 * that does not fit beside its name moves under it whole, since it may say what
 * the machine needs. A rule sets the section apart from what stands above it.
 */
export function PaperRows({ heading, icon, rows, empty }: PaperRowsProps) {
  return (
    <section
      aria-label={heading}
      className="border-foreground/8 shrink-0 not-first:mt-1 not-first:border-t"
    >
      <ViewerSectionHeading icon={icon} ruled={false}>
        {heading}
      </ViewerSectionHeading>
      {rows.length === 0 ? (
        <p className="viewer-inset-x min-h-viewer-fact-row text-foreground-alt flex items-center text-xs text-pretty">
          {empty}
        </p>
      ) : (
        <ul className="max-w-viewer-table">
          {rows.map((row) => (
            <li
              key={row.key}
              className="viewer-inset-x min-h-viewer-fact-row flex items-baseline gap-2 py-1 text-xs"
            >
              <div className="flex min-w-0 flex-1 flex-wrap gap-x-2">
                <span
                  className="text-foreground max-w-full truncate"
                  title={row.title}
                >
                  {row.title}
                </span>
                {row.note && (
                  <span className="text-foreground-alt max-w-full break-words">
                    {row.note}
                  </span>
                )}
              </div>
              <StatusChip tone={row.chip.tone}>{row.chip.label}</StatusChip>
            </li>
          ))}
        </ul>
      )}
    </section>
  )
}
