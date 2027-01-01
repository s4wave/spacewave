import {
  JobState,
  type Printer,
  Sides,
} from '@go/github.com/s4wave/spacewave/paper/printer/printer.pb.js'
import {
  ColorMode,
  type Scanner,
  Source,
} from '@go/github.com/s4wave/spacewave/paper/scanner/scanner.pb.js'
import { State } from '@go/github.com/s4wave/spacewave/paper/paper.pb.js'
import { DevicePaperView } from '@s4wave/app/paper/DevicePaperView.js'
import type { PaperPath } from '@s4wave/app/paper/paper-path.js'
import type { PrintJobRow } from '@s4wave/app/paper/printer/print-jobs.js'
import { PrinterView } from '@s4wave/app/paper/printer/PrinterView.js'
import type { ScanPages } from '@s4wave/app/paper/scanner/scan-pages.js'
import { ScannerView } from '@s4wave/app/paper/scanner/ScannerView.js'
import { useParams } from '@s4wave/web/router/router-context.js'

const noop = () => {}

const printer: Printer = {
  identity: {
    id: 'p',
    name: 'Office printer',
    makeAndModel: 'Example Laser 200',
  },
  state: State.IDLE,
  color: true,
  twoSided: true,
  documentFormats: ['application/pdf', 'image/jpeg'],
}

const scanner: Scanner = {
  identity: {
    id: 's',
    name: 'Office scanner',
    makeAndModel: 'Example Laser 200',
  },
  state: State.IDLE,
  sources: [
    { source: Source.GLASS, colorModes: [ColorMode.GRAY, ColorMode.COLOR] },
    { source: Source.FEEDER, colorModes: [ColorMode.GRAY, ColorMode.COLOR] },
    {
      source: Source.FEEDER_TWO_SIDED,
      colorModes: [ColorMode.GRAY, ColorMode.COLOR],
    },
  ],
}

const both: PaperPath[] = [
  {
    key: 'a',
    device: 'Studio Mac',
    note: 'Local network',
    chip: { label: 'Ready', tone: 'success' },
    usable: true,
  },
  {
    key: 'b',
    device: 'Office server with a rather long name',
    note: 'Cloud',
    chip: { label: 'Ready', tone: 'success' },
    usable: true,
  },
]

const away: PaperPath[] = both.map((path) => ({
  ...path,
  note: undefined,
  chip: { label: 'Offline', tone: 'neutral' },
  usable: false,
}))

const jobs: PrintJobRow[] = [
  {
    id: 3,
    name: 'Contract, final version with every appendix.pdf',
    state: JobState.STOPPED,
    detail: 'Load Letter paper in tray 1',
  },
  { id: 2, name: 'Map.jpg', state: JobState.PRINTING },
  { id: 1, name: 'Letter.pdf', state: JobState.COMPLETED },
]

// blank is a white page of Letter paper.
const blank = `data:image/svg+xml,${encodeURIComponent('<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 85 110"><rect width="85" height="110" fill="#fff"/><path d="M12 16h40M12 26h60M12 32h60M12 38h48" stroke="#999" stroke-width="2"/></svg>')}`

const pages: ScanPages = {
  pages: [1, 2, 3].map((id) => ({ id, url: blank, page: {}, jpeg: [] })),
}

/** drawPrinter draws the Printer viewer in one state. */
function drawPrinter(props: Partial<Parameters<typeof PrinterView>[0]>) {
  return (
    <PrinterView
      name="Office printer"
      status={null}
      printer={printer}
      paths={both}
      jobs={[]}
      settings={{ sides: Sides.ONE }}
      onSettings={noop}
      onPrint={noop}
      {...props}
    />
  )
}

/** drawScanner draws the Scanner viewer in one state. */
function drawScanner(props: Partial<Parameters<typeof ScannerView>[0]>) {
  return (
    <ScannerView
      name="Office scanner"
      status={null}
      scanner={scanner}
      paths={both}
      document={{ pages: [] }}
      saving={false}
      choices={{
        source: Source.GLASS,
        colorMode: ColorMode.GRAY,
        size: 'letter',
      }}
      onChoices={noop}
      onScan={noop}
      onStop={noop}
      onRemove={noop}
      onSave={noop}
      {...props}
    />
  )
}

// fixtures are the states of the paper viewers by the route's state segment.
const fixtures: Record<string, () => React.ReactNode> = {
  printer: () => drawPrinter({}),
  printing: () => drawPrinter({ jobs }),
  'printer-away': () => drawPrinter({ printer: undefined, paths: away, jobs }),
  'printer-alone': () => drawPrinter({ printer: undefined, paths: [] }),
  'printer-loading': () =>
    drawPrinter({
      name: '',
      printer: undefined,
      paths: [],
      status: { state: 'waiting', what: 'the printer' },
    }),
  scanner: () => drawScanner({}),
  feeder: () =>
    drawScanner({
      choices: {
        source: Source.FEEDER_TWO_SIDED,
        colorMode: ColorMode.GRAY,
        size: 'letter',
      },
    }),
  scanning: () => drawScanner({ document: { ...pages, scan: {} } }),
  again: () => drawScanner({ document: { ...pages, scan: { replace: 2 } } }),
  scanned: () => drawScanner({ document: pages }),
  'scan-failed': () =>
    drawScanner({
      document: { ...pages, error: 'The scanner stopped: a sheet is jammed.' },
    }),
  'scanner-away': () =>
    drawScanner({ scanner: undefined, paths: away, document: pages }),
  found: () => (
    <DevicePaperView
      device="Studio Mac"
      status={null}
      machines={[
        { kind: 'printer', identity: printer.identity ?? {}, status: printer },
        { kind: 'scanner', identity: scanner.identity ?? {}, status: scanner },
      ]}
      searching={false}
      onOpen={noop}
      back={noop}
    />
  ),
  searching: () => (
    <DevicePaperView
      device="Studio Mac"
      status={null}
      machines={[]}
      searching
      onOpen={noop}
      back={noop}
    />
  ),
}

/** PaperDebug draws a paper viewer in the state the route names. */
export function PaperDebug() {
  const { state } = useParams()
  const draw = fixtures[state ?? ''] ?? fixtures.printer
  return (
    <div className="bg-background viewer-pane flex h-full w-full flex-col">
      <h1 className="sr-only">Printers and scanners</h1>
      {draw()}
    </div>
  )
}
