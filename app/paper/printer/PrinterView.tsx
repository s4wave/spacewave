import { useId, useRef } from 'react'
import { LuFileText, LuPrinter } from 'react-icons/lu'

import {
  type Printer as PrinterStatus,
  type PrintSettings,
  Sides,
} from '@go/github.com/s4wave/spacewave/paper/printer/printer.pb.js'
import { ViewerBar } from '@s4wave/web/object/ViewerBar.js'
import {
  ViewerStatus,
  type ViewerStatusProps,
} from '@s4wave/web/object/ViewerStatus.js'
import { SegmentedControl } from '@s4wave/web/ui/SegmentedControl.js'
import { StatusChip } from '@s4wave/web/ui/table/Table.js'

import type { PaperPath } from '../paper-path.js'
import { PaperPaths } from '../PaperPaths.js'
import { PaperRows } from '../PaperRows.js'
import { describeJob, type PrintJobRow } from './print-jobs.js'

const sidesOptions = [
  { value: Sides.ONE, label: 'One-sided' },
  { value: Sides.TWO_LONG_EDGE, label: 'Two-sided' },
]

const colorOptions = [
  { value: 'color', label: 'Color' },
  { value: 'mono', label: 'Black & white' },
]

/** PrinterViewProps are the printer's live state and the person's choices. */
export interface PrinterViewProps {
  name: string
  // status covers the body until the Printer arrives or after it is lost.
  status: ViewerStatusProps | null
  // printer is what the best path reports, unset while none works.
  printer?: PrinterStatus
  paths: PaperPath[]
  jobs: PrintJobRow[]
  settings: PrintSettings
  onSettings: (change: PrintSettings) => void
  onPrint: (files: File[]) => void
}

/**
 * PrinterView prints files. Its bar offers Print while a Device reaches the
 * printer, over the choices the printer has, the documents sent and the
 * Devices that reach it.
 */
export function PrinterView({
  name,
  status,
  printer,
  paths,
  jobs,
  settings,
  onSettings,
  onPrint,
}: PrinterViewProps) {
  // The bar's press opens the file picker, whose choice prints.
  const pickerRef = useRef<HTMLInputElement>(null)
  const copiesId = useId()
  return (
    <div className="bg-background-primary flex h-full w-full min-w-0 flex-col overflow-hidden">
      <ViewerBar
        icon={<LuPrinter />}
        title={name || 'Printer'}
        description={printer?.identity?.makeAndModel}
        state={
          paths[0] && (
            <StatusChip tone={paths[0].chip.tone}>
              {paths[0].chip.label}
            </StatusChip>
          )
        }
        actions={
          printer && [
            {
              id: 'print',
              label: 'Print files',
              icon: <LuPrinter />,
              variant: 'primary',
              onClick: () => pickerRef.current?.click(),
            },
          ]
        }
      />
      {status && <ViewerStatus {...status} />}
      {printer && (
        <div className="viewer-inset-x border-foreground/8 flex shrink-0 flex-wrap items-center gap-2 border-b py-2">
          <input
            ref={pickerRef}
            type="file"
            multiple
            hidden
            aria-label="Files to print"
            accept={printer.documentFormats
              ?.filter((format) => format !== 'application/octet-stream')
              .join(',')}
            onChange={(event) => {
              onPrint([...(event.target.files ?? [])])
              event.target.value = ''
            }}
          />
          <label
            htmlFor={copiesId}
            className="text-foreground-alt text-xs font-medium select-none"
          >
            Copies
          </label>
          <input
            id={copiesId}
            type="number"
            min={1}
            max={99}
            value={settings.copies || 1}
            className="focus-ring bg-foreground/5 text-foreground h-8 w-14 rounded-md px-2 text-xs tabular-nums pointer-coarse:h-11"
            onChange={(event) =>
              onSettings({
                copies: Math.min(
                  99,
                  Math.max(1, event.target.valueAsNumber || 1),
                ),
              })
            }
          />
          {printer.twoSided && (
            <SegmentedControl
              label="Sides"
              className="w-44"
              options={sidesOptions}
              value={settings.sides ?? Sides.ONE}
              onChange={(sides) => onSettings({ sides })}
            />
          )}
          {printer.color && (
            <SegmentedControl
              label="Color"
              className="w-48"
              options={colorOptions}
              value={settings.monochrome ? 'mono' : 'color'}
              onChange={(value) => onSettings({ monochrome: value === 'mono' })}
            />
          )}
        </div>
      )}
      {!status && (
        <div className="min-h-0 flex-1 overflow-auto pb-2">
          {jobs.length !== 0 && (
            <PaperRows
              heading="Sent"
              icon={<LuFileText className="text-foreground-alt" />}
              rows={jobs.map((job) => ({
                key: String(job.id),
                title: job.name,
                note: job.detail,
                chip: describeJob(job.state),
              }))}
            />
          )}
          <PaperPaths paths={paths} />
        </div>
      )}
    </div>
  )
}
