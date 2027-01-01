import { useCallback, useReducer, useRef, useState } from 'react'

import {
  type PrintSettings,
  Scaling,
  Sides,
} from '@go/github.com/s4wave/spacewave/paper/printer/printer.pb.js'
import { useStreamingResource } from '@aptre/bldr-sdk/hooks/useStreamingResource.js'
import { PrinterHandle, PrinterTypeID } from '@s4wave/sdk/paper/paper.js'
import { useAccessTypedHandle } from '@s4wave/web/hooks/useAccessTypedHandle.js'
import {
  getObjectKey,
  type ObjectViewerComponentProps,
} from '@s4wave/web/object/object.js'
import { useObjectName } from '@s4wave/web/object/object-viewer-context.js'
import { resourceStatus } from '@s4wave/web/object/ViewerStatus.js'

import { describePaperPath } from '../paper-path.js'
import { printJobsReducer } from './print-jobs.js'
import { PrinterView } from './PrinterView.js'

/** PrinterViewer prints files on the printer of a Printer object. */
export function PrinterViewer({
  objectInfo,
  worldState,
}: ObjectViewerComponentProps) {
  // Watch the Printer with every path to it.
  const handle = useAccessTypedHandle(
    worldState,
    getObjectKey(objectInfo),
    PrinterHandle,
    PrinterTypeID,
  )
  const watch = useStreamingResource(
    handle,
    useCallback((h: PrinterHandle, signal: AbortSignal) => h.watch(signal), []),
    [],
  )
  const printer = watch.value?.printer
  useObjectName(printer?.name)
  const paths = watch.value?.paths ?? []
  const drawn = paths.map((p) => describePaperPath(p.path, p.status))

  // Print one-sided at actual size unless the person chooses otherwise.
  const [settings, setSettings] = useState<PrintSettings>({
    copies: 1,
    sides: Sides.ONE,
    scaling: Scaling.ACTUAL_SIZE,
  })

  // Send each file as a job and follow it to its end.
  const [jobs, dispatch] = useReducer(printJobsReducer, [])
  const nextId = useRef(0)
  const print = async (h: PrinterHandle, file: File) => {
    const id = nextId.current++
    dispatch({ type: 'add', id, name: file.name })
    try {
      for await (const progress of h.print(file, file.name, settings)) {
        dispatch({ type: 'report', id, progress })
      }
      dispatch({ type: 'fail', id, message: 'The Device stopped reporting.' })
    } catch (err) {
      const message = err instanceof Error ? err.message : String(err)
      dispatch({ type: 'fail', id, message })
    }
  }

  return (
    <PrinterView
      name={printer?.name ?? ''}
      status={printer ? null : resourceStatus('the printer', handle, watch)}
      printer={drawn[0]?.usable ? paths[0].status : undefined}
      paths={drawn}
      jobs={jobs}
      settings={settings}
      onSettings={(change) => setSettings((prev) => ({ ...prev, ...change }))}
      onPrint={(files) => {
        const h = handle.value
        if (h) for (const file of files) void print(h, file)
      }}
    />
  )
}
