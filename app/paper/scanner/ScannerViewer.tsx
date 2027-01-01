import {
  useCallback,
  useEffect,
  useEffectEvent,
  useReducer,
  useRef,
  useState,
} from 'react'

import {
  ColorMode,
  Source,
} from '@go/github.com/s4wave/spacewave/paper/scanner/scanner.pb.js'
import { useStreamingResource } from '@aptre/bldr-sdk/hooks/useStreamingResource.js'
import { ScannerHandle, ScannerTypeID } from '@s4wave/sdk/paper/paper.js'
import { downloadBlob } from '@s4wave/web/download.js'
import { useAccessTypedHandle } from '@s4wave/web/hooks/useAccessTypedHandle.js'
import {
  getObjectKey,
  type ObjectViewerComponentProps,
} from '@s4wave/web/object/object.js'
import { useObjectName } from '@s4wave/web/object/object-viewer-context.js'
import { resourceStatus } from '@s4wave/web/object/ViewerStatus.js'
import { toast } from '@s4wave/web/ui/toaster.js'

import { describePaperPath } from '../paper-path.js'
import { fitScanChoices, type ScanChoices } from './scan-choices.js'
import { scanPagesReducer } from './scan-pages.js'
import { ScannerView } from './ScannerView.js'

// paperSizes are the sizes a person chooses from, in hundredths of a
// millimeter.
const paperSizes = {
  letter: { width: 21590, height: 27940 },
  a4: { width: 21000, height: 29700 },
}

/** ScannerViewer scans pages on the scanner of a Scanner object. */
export function ScannerViewer({
  objectInfo,
  worldState,
}: ObjectViewerComponentProps) {
  // Watch the Scanner with every path to it.
  const handle = useAccessTypedHandle(
    worldState,
    getObjectKey(objectInfo),
    ScannerHandle,
    ScannerTypeID,
  )
  const watch = useStreamingResource(
    handle,
    useCallback((h: ScannerHandle, signal: AbortSignal) => h.watch(signal), []),
    [],
  )
  const scanner = watch.value?.scanner
  useObjectName(scanner?.name)
  const paths = watch.value?.paths ?? []
  const drawn = paths.map((p) => describePaperPath(p.path, p.status))

  // Keep the document in this viewer until it is saved.
  const [doc, dispatch] = useReducer(scanPagesReducer, { pages: [] })
  const [saving, setSaving] = useState(false)
  const [picked, setPicked] = useState<ScanChoices>({
    source: Source.GLASS,
    colorMode: ColorMode.GRAY,
    size: 'letter',
  })
  const choices = fitScanChoices(picked, paths[0]?.status)

  // Release the pictures and end a running scan with the viewer.
  const nextId = useRef(0)
  const running = useRef<AbortController>(null)
  const release = useEffectEvent(() => {
    running.current?.abort()
    for (const page of doc.pages) URL.revokeObjectURL(page.url)
  })
  useEffect(() => () => release(), [])

  // Add each page as it arrives. Stopping keeps the pages that did.
  const scan = async (replace?: number) => {
    const h = handle.value
    if (!h || running.current) return
    const abort = new AbortController()
    running.current = abort
    dispatch({ type: 'start', replace })
    let error: string | undefined
    try {
      const { source, colorMode, size } = choices
      const settings = { source, colorMode, size: paperSizes[size] }
      for await (const page of h.scan(settings, abort.signal)) {
        const url = URL.createObjectURL(
          new Blob(page.jpeg, { type: 'image/jpeg' }),
        )
        dispatch({
          type: 'page',
          page: { ...page, id: nextId.current++, url },
        })
      }
    } catch (err) {
      if (!abort.signal.aborted) {
        error = err instanceof Error ? err.message : String(err)
      }
    }
    running.current = null
    dispatch({ type: 'end', error })
  }

  // Write the document and hand it to the browser to save.
  const save = async () => {
    const h = handle.value
    if (!h) {
      toast.error('The PDF can be saved once the Space is back.')
      return
    }
    setSaving(true)
    try {
      const pdf = await h.buildPdf(doc.pages)
      const day = new Date().toLocaleDateString('sv')
      downloadBlob(pdf, `Scan ${day}.pdf`)
    } catch (err) {
      const message = err instanceof Error ? err.message : String(err)
      toast.error(`Could not save the PDF: ${message}`)
    }
    setSaving(false)
  }

  return (
    <ScannerView
      name={scanner?.name ?? ''}
      status={scanner ? null : resourceStatus('the scanner', handle, watch)}
      scanner={drawn[0]?.usable ? paths[0].status : undefined}
      paths={drawn}
      document={doc}
      saving={saving}
      choices={choices}
      onChoices={(change) => setPicked((prev) => ({ ...prev, ...change }))}
      onScan={(replace) => void scan(replace)}
      onStop={() => running.current?.abort()}
      onRemove={(id) => {
        const page = doc.pages.find((p) => p.id === id)
        if (page) URL.revokeObjectURL(page.url)
        dispatch({ type: 'remove', id })
      }}
      onSave={() => void save()}
    />
  )
}
