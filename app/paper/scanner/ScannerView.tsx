import { LuDownload, LuScanLine, LuSquare } from 'react-icons/lu'

import {
  type Scanner as ScannerStatus,
  Source,
} from '@go/github.com/s4wave/spacewave/paper/scanner/scanner.pb.js'
import {
  ViewerBar,
  type ViewerBarAction,
} from '@s4wave/web/object/ViewerBar.js'
import { ViewerNotice } from '@s4wave/web/object/ViewerNotice.js'
import {
  ViewerStatus,
  type ViewerStatusProps,
} from '@s4wave/web/object/ViewerStatus.js'
import { StatusChip } from '@s4wave/web/ui/table/Table.js'

import type { PaperPath } from '../paper-path.js'
import { PaperPaths } from '../PaperPaths.js'
import { ScanPageGrid } from './ScanPageGrid.js'
import type { ScanChoices } from './scan-choices.js'
import { ScanControls } from './ScanControls.js'
import type { ScanPages } from './scan-pages.js'

/** ScannerViewProps are the scanner's live state and the document so far. */
export interface ScannerViewProps {
  name: string
  // status covers the body until the Scanner arrives or after it is lost.
  status: ViewerStatusProps | null
  // scanner is what the best path reports, unset while none works.
  scanner?: ScannerStatus
  paths: PaperPath[]
  document: ScanPages
  // saving is set while the PDF is written.
  saving: boolean
  choices: ScanChoices
  onChoices: (change: Partial<ScanChoices>) => void
  // onScan scans the next page, or replaces the page with the given id.
  onScan: (replace?: number) => void
  onStop: () => void
  onRemove: (id: number) => void
  onSave: () => void
}

/** scanActions returns the bar's presses that work now. */
function scanActions({
  document: doc,
  saving,
  source,
  onScan,
  onStop,
  onSave,
}: Pick<
  ScannerViewProps,
  'document' | 'saving' | 'onScan' | 'onStop' | 'onSave'
> & { source?: Source }): ViewerBarAction[] {
  // A running scan can only stop.
  if (doc.scan) {
    return [{ id: 'stop', label: 'Stop', icon: <LuSquare />, onClick: onStop }]
  }

  // Scanning needs a scanner. Saving needs only pages.
  const actions: ViewerBarAction[] = []
  if (source !== undefined) {
    actions.push({
      id: 'scan',
      label:
        source === Source.GLASS
          ? `Scan page ${doc.pages.length + 1}`
          : 'Scan sheets',
      icon: <LuScanLine />,
      variant: 'primary',
      onClick: () => onScan(),
    })
  }
  if (doc.pages.length !== 0) {
    actions.push({
      id: 'save',
      label: saving ? 'Saving PDF…' : 'Save PDF',
      icon: <LuDownload />,
      disabled: saving,
      onClick: onSave,
    })
  }
  return actions
}

/**
 * ScannerView collects pages into one document. The bar scans while a Device
 * reaches the scanner, and saves once there are pages. Pages stay when the
 * scanner leaves, so a finished document can always be saved.
 */
export function ScannerView({
  name,
  status,
  scanner,
  paths,
  document: doc,
  saving,
  choices,
  onChoices,
  onScan,
  onStop,
  onRemove,
  onSave,
}: ScannerViewProps) {
  return (
    <div className="bg-background-primary flex h-full w-full min-w-0 flex-col overflow-hidden">
      <ViewerBar
        icon={<LuScanLine />}
        title={name || 'Scanner'}
        description={scanner?.identity?.makeAndModel}
        state={
          paths[0] && (
            <StatusChip tone={paths[0].chip.tone}>
              {paths[0].chip.label}
            </StatusChip>
          )
        }
        actions={scanActions({
          document: doc,
          saving,
          source: scanner ? choices.source : undefined,
          onScan,
          onStop,
          onSave,
        })}
      />
      {status && <ViewerStatus {...status} />}
      {doc.error && (
        <ViewerNotice tone="alert" role="alert">
          {doc.error}
        </ViewerNotice>
      )}
      {scanner && (
        <ScanControls
          scanner={scanner}
          choices={choices}
          disabled={!!doc.scan}
          onChoices={onChoices}
        />
      )}
      {(!status || doc.pages.length !== 0) && (
        <div className="min-h-0 flex-1 overflow-auto pb-2">
          <ScanPageGrid
            document={doc}
            source={scanner ? choices.source : undefined}
            onScan={onScan}
            onRemove={onRemove}
          />
          {!status && <PaperPaths paths={paths} />}
        </div>
      )}
    </div>
  )
}
