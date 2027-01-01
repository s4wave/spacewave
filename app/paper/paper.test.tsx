import { cleanup, fireEvent, render, screen } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'

import {
  JobState,
  Sides,
} from '@go/github.com/s4wave/spacewave/paper/printer/printer.pb.js'
import {
  ColorMode,
  Source,
} from '@go/github.com/s4wave/spacewave/paper/scanner/scanner.pb.js'
import { State } from '@go/github.com/s4wave/spacewave/paper/paper.pb.js'
import {
  DeviceAvailabilityState,
  DeviceCapabilityState,
  DeviceLinkPathClass,
  DeviceSetupState,
  type Device,
} from '@s4wave/sdk/device/device.pb.js'

import { describePaperPath } from './paper-path.js'
import { printJobsReducer } from './printer/print-jobs.js'
import { PrinterView } from './printer/PrinterView.js'
import { fitScanChoices } from './scanner/scan-choices.js'
import { type ScanPages, scanPagesReducer } from './scanner/scan-pages.js'
import { ScannerView } from './scanner/ScannerView.js'

afterEach(cleanup)

const device: Device = {
  peerId: 'peer',
  label: 'Studio',
  setupState: DeviceSetupState.DEVICE_SESSION_READY,
  capabilities: [
    {
      id: 'paper',
      kind: 'paper',
      state: DeviceCapabilityState.AVAILABLE,
      link: { protocolId: 'paper/x' },
    },
  ],
}

describe('describePaperPath', () => {
  const online = { device, state: DeviceAvailabilityState.ONLINE }
  it.each([
    ['Ready', online, { identity: { id: 'p' }, state: State.IDLE }, true],
    [
      'No answer',
      online,
      { identity: { id: 'p' }, state: State.UNREACHABLE },
      false,
    ],
    ['Connecting', online, undefined, false],
    [
      'Offline',
      { device, state: DeviceAvailabilityState.OFFLINE },
      undefined,
      false,
    ],
    ['Not shared', { device: { label: 'Studio' } }, undefined, false],
  ])('says %s', (label, availability, status, usable) => {
    const path = describePaperPath({ device: availability }, status)
    expect(path.chip.label).toBe(label)
    expect(path.usable).toBe(usable)
  })

  it('names the link, or what the machine needs', () => {
    const path = {
      device: { ...online, linkPathClass: DeviceLinkPathClass.LAN },
    }
    const identity = { id: 'p' }
    expect(describePaperPath(path, { identity }).note).toBe('Local network')
    expect(
      describePaperPath(path, { identity, detail: 'Load paper' }).note,
    ).toBe('Load paper')
  })
})

describe('printJobsReducer', () => {
  it('keeps the end of a job when its stream closes', () => {
    let jobs = printJobsReducer([], { type: 'add', id: 1, name: 'a.pdf' })
    jobs = printJobsReducer(jobs, {
      type: 'report',
      id: 1,
      progress: { state: JobState.COMPLETED },
    })
    jobs = printJobsReducer(jobs, { type: 'fail', id: 1, message: 'closed' })
    expect(jobs[0].state).toBe(JobState.COMPLETED)
  })
})

describe('scanPagesReducer', () => {
  const page = (id: number) => ({ id, url: `blob:${id}`, page: {}, jpeg: [] })
  const three: ScanPages = { pages: [page(1), page(2), page(3)] }

  it('replaces a page in its place, and only when the new one arrives', () => {
    let doc = scanPagesReducer(three, { type: 'start', replace: 2 })
    expect(doc.pages.map((p) => p.id)).toEqual([1, 2, 3])
    doc = scanPagesReducer(doc, { type: 'page', page: page(4) })
    expect(doc.pages.map((p) => p.id)).toEqual([1, 4, 3])
  })

  it('keeps every page when a scan fails', () => {
    let doc = scanPagesReducer(three, { type: 'start', replace: 2 })
    doc = scanPagesReducer(doc, { type: 'end', error: 'jam' })
    expect(doc).toEqual({ ...three, error: 'jam' })
  })
})

describe('fitScanChoices', () => {
  const choices = {
    source: Source.GLASS,
    colorMode: ColorMode.GRAY,
    size: 'a4' as const,
  }

  it('takes what the scanner has when it lacks a choice', () => {
    const scanner = {
      sources: [{ source: Source.FEEDER, colorModes: [ColorMode.COLOR] }],
    }
    expect(fitScanChoices(choices, scanner)).toEqual({
      source: Source.FEEDER,
      colorMode: ColorMode.COLOR,
      size: 'a4',
    })
  })

  it('keeps the choices a scanner can do, or has not listed', () => {
    const scanner = { sources: [{ colorModes: [0, 1] }, { source: 1 }] }
    expect(fitScanChoices(choices, scanner)).toEqual(choices)
    expect(fitScanChoices(choices, {})).toEqual(choices)
  })
})

describe('PrinterView', () => {
  const props = {
    name: 'Office',
    status: null,
    paths: [],
    jobs: [],
    settings: { sides: Sides.ONE },
    onSettings: vi.fn(),
    onPrint: vi.fn(),
  }

  it('prints the picked files', () => {
    render(
      <PrinterView
        {...props}
        printer={{ documentFormats: ['application/pdf'] }}
      />,
    )
    const file = new File(['x'], 'a.pdf', { type: 'application/pdf' })
    fireEvent.change(screen.getByLabelText('Files to print'), {
      target: { files: [file] },
    })
    expect(props.onPrint).toHaveBeenCalledWith([file])
    // A printer that only prints black on one side offers neither choice.
    expect(screen.queryByRole('radiogroup')).toBeNull()
  })

  it('offers no print without a path', () => {
    render(<PrinterView {...props} />)
    expect(screen.queryByRole('button', { name: 'Print files' })).toBeNull()
    expect(screen.getByText(/No Device reaches it/)).toBeDefined()
  })
})

describe('ScannerView', () => {
  it('offers sides only for a feeder that has both', () => {
    const onChoices = vi.fn()
    const view = (source: Source) => (
      <ScannerView
        name="Office"
        status={null}
        paths={[]}
        scanner={{
          sources: [{}, { source: Source.FEEDER }, { source: 2 }],
        }}
        document={{ pages: [] }}
        saving={false}
        choices={{ source, colorMode: ColorMode.GRAY, size: 'letter' }}
        onChoices={onChoices}
        onScan={vi.fn()}
        onStop={vi.fn()}
        onRemove={vi.fn()}
        onSave={vi.fn()}
      />
    )
    const { rerender } = render(view(Source.GLASS))
    expect(screen.queryByRole('radio', { name: 'Two-sided' })).toBeNull()
    fireEvent.click(screen.getByRole('radio', { name: 'Feeder' }))
    expect(onChoices).toHaveBeenLastCalledWith({ source: Source.FEEDER })
    rerender(view(Source.FEEDER))
    fireEvent.click(screen.getByRole('radio', { name: 'Two-sided' }))
    expect(onChoices).toHaveBeenLastCalledWith({
      source: Source.FEEDER_TWO_SIDED,
    })
  })

  it('saves the pages after the scanner left', () => {
    const onSave = vi.fn()
    render(
      <ScannerView
        name="Office"
        status={null}
        paths={[]}
        document={{ pages: [{ id: 1, url: 'blob:1', page: {}, jpeg: [] }] }}
        saving={false}
        choices={{
          source: Source.GLASS,
          colorMode: ColorMode.GRAY,
          size: 'letter',
        }}
        onChoices={vi.fn()}
        onScan={vi.fn()}
        onStop={vi.fn()}
        onRemove={vi.fn()}
        onSave={onSave}
      />,
    )
    expect(screen.queryByRole('button', { name: /Scan/ })).toBeNull()
    fireEvent.click(screen.getByRole('button', { name: 'Save PDF' }))
    expect(onSave).toHaveBeenCalledOnce()
  })
})
