import { LuRotateCw, LuX } from 'react-icons/lu'

import { Source } from '@go/github.com/s4wave/spacewave/paper/scanner/scanner.pb.js'
import { cn } from '@s4wave/web/style/utils.js'

import type { ScanPages } from './scan-pages.js'

/** ScanPageGridProps are the pages and what a person may do with each. */
interface ScanPageGridProps {
  document: ScanPages
  // source is where the next page comes from, unset while no Device reaches
  // the scanner.
  source?: Source
  onScan: (replace: number) => void
  onRemove: (id: number) => void
}

const pressClass =
  'focus-ring text-foreground-alt hover:bg-foreground/5 hover:text-foreground flex size-6 items-center justify-center rounded pointer-coarse:size-11 [&_svg]:size-3.5'

/**
 * ScanPageGrid shows the pages in order, with the running scan as the next one,
 * or says how to place the first.
 */
export function ScanPageGrid({
  document: { pages, scan },
  source,
  onScan,
  onRemove,
}: ScanPageGridProps) {
  // Without pages the reader needs only to know where the paper goes.
  if (pages.length === 0 && !scan) {
    if (source === undefined) return null
    return (
      <p className="viewer-inset-x text-foreground-alt py-6 text-center text-xs text-pretty">
        {source === Source.GLASS
          ? 'Place a page face down on the glass.'
          : 'Load the sheets into the feeder.'}
      </p>
    )
  }
  return (
    <ol aria-label="Pages" className="viewer-inset-x flex flex-wrap gap-3 py-3">
      {pages.map((page, index) => (
        <li key={page.id} className="flex w-32 flex-col gap-1">
          <img
            src={page.url}
            alt={`Page ${index + 1}`}
            className={cn(
              'border-foreground/10 aspect-3/4 w-full rounded border bg-white object-contain',
              scan?.replace === page.id && 'opacity-40',
            )}
          />
          <div className="text-foreground-alt flex h-6 items-center text-xs tabular-nums pointer-coarse:h-11">
            <span className="flex-1">{index + 1}</span>
            {!scan && source === Source.GLASS && (
              <button
                type="button"
                className={pressClass}
                title="Scan again"
                aria-label={`Scan page ${index + 1} again`}
                onClick={() => onScan(page.id)}
              >
                <LuRotateCw aria-hidden />
              </button>
            )}
            {!scan && (
              <button
                type="button"
                className={pressClass}
                title="Remove"
                aria-label={`Remove page ${index + 1}`}
                onClick={() => onRemove(page.id)}
              >
                <LuX aria-hidden />
              </button>
            )}
          </div>
        </li>
      ))}
      {scan && scan.replace === undefined && (
        <li
          role="status"
          className="border-foreground/15 text-foreground-alt flex aspect-3/4 w-32 items-center justify-center self-start rounded border border-dashed text-xs motion-safe:animate-pulse"
        >
          Scanning
        </li>
      )}
    </ol>
  )
}
