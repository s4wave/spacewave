import {
  useCallback,
  useEffect,
  useMemo,
  useReducer,
  useRef,
  useState,
  type ReactNode,
  type RefObject,
} from 'react'
import {
  LuChevronDown,
  LuChevronUp,
  LuFileText,
  LuKeyboard,
  LuLoader,
  LuPencil,
  LuSave,
  LuSearch,
  LuX,
} from 'react-icons/lu'
import { useAbortSignal, useLatestRef } from '@aptre/bldr-react'
import {
  useResource,
  type Resource,
} from '@aptre/bldr-sdk/hooks/useResource.js'

import {
  CodeView,
  PlainKeymap,
  type CodeViewStatus,
  type Editor,
  type Keymap,
  type SearchStatus,
  type View,
} from '@s4wave/code/CodeView.js'
import { languages } from '@s4wave/code/languages.js'
import { CommandFocusContext } from '@s4wave/sdk/command/command.pb.js'
import type {
  FSHandle,
  TreeUploadExpect,
  TreeUploadResult,
} from '@s4wave/sdk/unixfs/handle.js'
import { normalizeUnixFSLookupPath } from '@s4wave/sdk/unixfs/path.js'
import { FocusContextProvider } from '@s4wave/web/command/FocusContext.js'
import { useUnixFSHandle } from '@s4wave/web/hooks/useUnixFSHandle.js'
import {
  ViewerBar,
  type ViewerBarAction,
} from '@s4wave/web/object/ViewerBar.js'
import { ViewerStatus } from '@s4wave/web/object/ViewerStatus.js'
import { cn } from '@s4wave/web/style/utils.js'
import { Button } from '@s4wave/web/ui/button.js'
import { toast } from '@s4wave/web/ui/toast.js'
import { useSaveHold } from '@s4wave/app/sobject/space-replay.js'

import { UnixFSOfflineNote } from './UnixFSOfflineNote.js'
import { readTextContent } from './read-text-content.js'
import {
  decodeText,
  deriveTextFileView,
  encodeText,
  initialTextFileState,
  reduceTextFile,
  type BackRead,
  type TextContent,
  type TextFileEvent,
  type TextFilePress,
  type TextFileView,
  type TextPreview,
} from './text-file.js'
import { useCodeVimMode, useLazyVimKeymap } from './useCodeVimMode.js'

export interface UnixFSTextFileViewerProps {
  rootHandle: Resource<FSHandle>
  path: string
  // readOnly says why the file cannot be written, such as a commit's files.
  // Edit then never shows.
  readOnly?: string
  // line is the 1-based line the read file scrolls to and highlights.
  line?: number
  // description is one muted line of what the file is, for the viewer's own
  // bar.
  description?: string
  // renderBar draws the viewer's presses in the bar that owns the pane, such
  // as the file browser's navigator. Without renderBar the viewer draws its
  // own ViewerBar.
  renderBar?: (presses: ReactNode) => ReactNode
}

// rowClass is a notice row under the bar, padded as the bar is.
const rowClass =
  'viewer-inset-x min-h-viewer-fact-row flex shrink-0 items-center gap-2 border-b border-foreground/8 py-1 text-xs'

// pressClass is the class for a press in a bar that is not a ViewerBar.
// Below a 28rem pane the press is its icon alone, as a ViewerBar press folds.
const pressClass =
  'focus-ring h-viewer-press w-viewer-press inline-flex shrink-0 items-center justify-center gap-1 rounded px-0 text-xs whitespace-nowrap select-none transition-colors aria-disabled:pointer-events-none aria-disabled:opacity-50 [&_svg]:size-3.5 pointer-coarse:min-h-11 pointer-coarse:min-w-11 @pane-md:w-auto @pane-md:px-2 @pane-md:pointer-coarse:min-w-0'

/** errorText is a failure's message without the Error prefix. */
function errorText(cause: unknown): string {
  return cause instanceof Error ? cause.message : String(cause)
}

/** baseName returns the last path segment. */
function baseName(path: string): string {
  return path.split('/').filter(Boolean).pop() ?? path
}

// vimModeLabel formats a Vim keymap mode name for the Spacewave status chrome.
function vimModeLabel(mode: string): string {
  switch (mode) {
    case 'normal':
      return 'NORMAL'
    case 'insert':
      return 'INSERT'
    case 'replace':
      return 'REPLACE'
    case 'visual':
      return 'VISUAL'
    case 'visual line':
      return 'V-LINE'
    case 'search':
      return 'SEARCH'
    case 'command':
      return 'COMMAND'
    default:
      return ''
  }
}

// barNote picks the bar's muted line: why a draft cannot save yet, else the
// dirty mark, else why it is read-only, else what the file is.
function barNote(
  view: TextFileView,
  dirty: boolean,
  saveHold: string | null | undefined,
  readOnly: string | undefined,
  description: string | undefined,
): string | undefined {
  if (saveHold && view.state === 'editing') return saveHold
  if (dirty) return 'Edited, not saved'
  if (readOnly) return readOnly
  return description
}

// buildPressActions maps the view's offered presses into ViewerBar actions.
function buildPressActions(
  view: TextFileView,
  dirty: boolean,
  saveHold: string | null | undefined,
  dispatch: (event: TextFileEvent) => void,
  onSave: (over: boolean) => void,
): ViewerBarAction[] {
  const pressAction: Record<TextFilePress, ViewerBarAction | null> = {
    edit: {
      id: 'edit',
      label: 'Edit',
      icon: <LuPencil />,
      variant: 'primary',
      onClick: () => view.state === 'shown' && dispatch({ type: 'edit' }),
    },
    save: {
      id: 'save',
      label: 'Save',
      icon: <LuSave />,
      variant: 'primary',
      disabled: !!saveHold,
      onClick: () => onSave(false),
    },
    saveover: {
      id: 'save',
      label: 'Save over theirs',
      icon: <LuSave />,
      variant: 'primary',
      disabled: !!saveHold,
      onClick: () => onSave(true),
    },
    saving: {
      id: 'save',
      label: 'Saving',
      icon: <LuLoader className="motion-safe:animate-spin" />,
      variant: 'primary',
      disabled: true,
      onClick: () => {},
    },
    discard: {
      id: 'discard',
      label: dirty ? 'Discard edits' : 'Done',
      icon: <LuX />,
      onClick: () => dispatch({ type: 'discard' }),
    },
    // Show theirs and Back to my edits sit in the changed notice.
    theirs: null,
    mine: null,
  }
  const presses =
    view.state === 'shown' || view.state === 'editing' ? view.presses : []
  return presses
    .map((p) => pressAction[p])
    .filter((a): a is ViewerBarAction => a !== null)
}

/**
 * readFresh reads the file at path through a new lookup under root. After the
 * store refuses an upload through root, the lookup stands on the version that
 * refused it, while a handle opened before can still read the earlier one.
 */
async function readFresh(
  root: FSHandle,
  path: string,
  signal: AbortSignal,
): Promise<TextContent> {
  const lookupPath = normalizeUnixFSLookupPath(path)
  if (!lookupPath) return readTextContent(root, signal)
  const { handle } = await root.lookupPath(lookupPath, signal)
  try {
    return await readTextContent(handle, signal)
  } finally {
    handle.release()
  }
}

/**
 * writeText writes text as the file at path under root while the file still
 * meets expect, and asks for the version it writes. A plain save that finds
 * the file removed recreates it only while nothing holds the path, so a
 * removal never reads as another writer's version. writeText sends no mode:
 * a mode never changes a file that exists. writeText takes no abort: a save
 * once sent runs until the Space decides the save.
 */
async function writeText(
  root: FSHandle,
  path: string,
  data: Uint8Array<ArrayBuffer>,
  expect: TreeUploadExpect,
): Promise<TreeUploadResult> {
  const blob = new Blob([data], { type: 'text/plain;charset=utf-8' })
  const upload = (expect: TreeUploadExpect) =>
    root.uploadTree([
      {
        kind: 'file',
        path: normalizeUnixFSLookupPath(path),
        expect,
        totalSize: BigInt(blob.size),
        stream: blob.stream(),
        wantVersion: true,
      },
    ])
  const result = await upload(expect)
  const removed = result.kind === 'conflict' && !result.version
  if (!removed || expect.kind !== 'version') return result
  return upload({ kind: 'missing' })
}

// notSavedNote is the toast for a save the Space did not take after its
// viewer closed.
function notSavedNote(path: string): string {
  return `Your edits to ${path.split('/').pop() || path} were not saved.`
}

// previewNote says why a preview offers no Edit.
const previewNote: Record<TextPreview, string> = {
  large: 'This preview is too large to edit here.',
  encoding: 'This file is not UTF-8 text, so you can’t edit it here.',
  endings: 'This file mixes line endings, so you can’t edit it here.',
}

/** VimModeBadge renders the active Vim mode and any pending command text in Spacewave chrome. */
function VimModeBadge({ status }: { status: CodeViewStatus }) {
  const label = vimModeLabel(status.mode)
  if (!label) return null
  return (
    <span
      role="status"
      data-testid="code-vim-mode"
      className="bg-foreground/8 text-foreground text-metadata inline-flex shrink-0 items-center gap-1.5 rounded px-1.5 py-0.5 font-mono font-medium select-none"
    >
      <span>{label}</span>
      {status.pending && (
        <span className="text-foreground-alt max-w-40 truncate">
          {status.pending}
        </span>
      )}
    </span>
  )
}

/** TextFilePresses draws the viewer's presses inside another component's bar. */
function TextFilePresses({
  actions,
  badge,
}: {
  actions: ViewerBarAction[]
  badge?: ReactNode
}) {
  if (actions.length === 0 && !badge) return null
  return (
    <div className="flex items-center gap-1">
      {badge}
      {actions.map((a) => (
        <button
          key={a.id}
          type="button"
          aria-disabled={a.disabled || undefined}
          aria-label={a.label}
          title={a.label}
          onClick={a.disabled ? undefined : a.onClick}
          className={cn(
            pressClass,
            a.variant === 'primary'
              ? 'border-brand/30 bg-brand/10 text-foreground hover:border-brand/50 hover:bg-brand/15 border'
              : 'text-foreground-alt hover:bg-foreground/5 hover:text-foreground',
          )}
        >
          <span className="contents" aria-hidden>
            {a.icon}
          </span>
          <span className="@pane-md:inline hidden">{a.label}</span>
        </button>
      ))}
    </div>
  )
}

/**
 * UnixFSTextFileViewer shows a text file and edits it in a draft saved
 * through one atomic World upload. text-file.ts derives what the viewer
 * shows. The draft lives in this viewer's state, so the draft lasts while
 * the viewer stays mounted. UnixFSFileViewer keys the viewer by the Space
 * id, object key and path. Only Discard edits or a landed save end the draft.
 */
export function UnixFSTextFileViewer({
  rootHandle,
  path,
  readOnly,
  line,
  description,
  renderBar,
}: UnixFSTextFileViewerProps) {
  // Read the file once per handle. Retry or a new handle reads the file again.
  const file = useUnixFSHandle(rootHandle, path)
  const content = useResource(
    file,
    async (handle, signal): Promise<TextContent | null> =>
      handle ? readTextContent(handle, signal) : null,
    [],
  )
  const [state, dispatch] = useReducer(reduceTextFile, initialTextFileState)
  const signal = useAbortSignal([path])
  // backRead is the read back in flight: its number, which ties the result
  // to the read in the reducer, and its abort, pressed when a save lands past
  // the read.
  const backRead = useRef<{ read: number; abort: AbortController } | null>(null)
  // editorRef holds the live draft Editor so Save snapshots doc.text() once
  // without copying the file string on every keystroke.
  const editorRef = useRef<Editor | null>(null)
  const draftDirtyRef = useRef(false)

  // Each landed read is the version a draft compares against, kept through a
  // later failed read.
  useEffect(() => {
    if (content.value) dispatch({ type: 'read', content: content.value })
  }, [content.value])

  // Keep the latest committed draft dirty flag for the imperative edit callback.
  const currentDraftDirty = state.draft?.dirty ?? false
  useEffect(() => {
    draftDirtyRef.current = currentDraftDirty
  }, [currentDraftDirty])

  // Derive what the viewer draws from the read and the draft, and whether the
  // Space takes a save now from its watched replay state.
  const view = deriveTextFileView(content, state, !readOnly)
  const saveHold = useSaveHold()

  // Submit only on a press, because reconnecting a Resource must not replay
  // a save.
  async function save(over: boolean) {
    // Take the draft's text once from the live editor, so typing after the
    // press is not saved and typing never copies the full file string.
    const root = rootHandle.value
    const draft = state.draft
    const editor = editorRef.current
    if (
      !root ||
      root.released ||
      !draft ||
      draft.saving ||
      !editor ||
      signal.aborted
    ) {
      return
    }
    const snapshot = editor.doc.text()

    // A plain Save expects the version the draft started from, and the store
    // refuses it inside the commit when another writer saved since.
    const expect: TreeUploadExpect = over
      ? { kind: 'overwrite' }
      : { kind: 'version', version: draft.from.version }
    dispatch({ type: 'save', over })

    // Write the draft in the file's line endings, LF for a file that had no
    // line break, and remember the save as a read of those bytes decodes it,
    // so a later read of the saved version compares equal.
    const data = encodeText(snapshot, draft.from.crlf)
    const { text, crlf } = decodeText(data, false)

    // Hold the root until the Space decides the save, which waits while the
    // Space opens: closing the viewer neither aborts it nor releases the
    // handle it runs on. A closed viewer shows a save it missed in a toast.
    const held = root.hold()
    let result: TreeUploadResult
    try {
      result = await writeText(held, path, data, expect)
    } catch (cause) {
      if (signal.aborted) toast.error(notSavedNote(path))
      else dispatch({ type: 'save-failed', error: errorText(cause) })
      return
    } finally {
      held.release()
    }
    if (signal.aborted) {
      if (result.kind !== 'written') toast.error(notSavedNote(path))
      return
    }

    // A landed save shows its text at the version it wrote. A refused save
    // offers Save over theirs and reads their version back.
    if (result.kind === 'written') {
      const version = result.versions[0]?.version
      if (!version) {
        dispatch({ type: 'save-failed', error: 'the save returned no version' })
        return
      }
      backRead.current?.abort.abort()
      dispatch({ type: 'saved', text, crlf, version })
      return
    }
    await readBack(root, 'refused')
  }

  // readBack reads the version that refused a save through the root the
  // upload checked against, since the file's own handle may still show the
  // version before that one. The refusal starts readBack, and Read again runs
  // readBack once more.
  async function readBack(root: FSHandle, start: 'refused' | 'back-reading') {
    const read = (backRead.current?.read ?? 0) + 1
    const abort = new AbortController()
    backRead.current = { read, abort }
    dispatch({ type: start, read })
    const readSignal = AbortSignal.any([signal, abort.signal])
    try {
      const content = await readFresh(root, path, readSignal)
      if (!readSignal.aborted) dispatch({ type: 'back-read', read, content })
    } catch (cause) {
      if (!readSignal.aborted) {
        dispatch({ type: 'back-failed', read, error: errorText(cause) })
      }
    }
  }

  // Only report dirty transitions to the reducer so steady-state typing
  // never triggers a React re-render.
  const handleEditorEdit = useCallback((editor: Editor) => {
    const dirty = editor.doc.dirty
    if (dirty === draftDirtyRef.current) return
    draftDirtyRef.current = dirty
    dispatch({ type: 'type', dirty, rev: editor.doc.rev })
  }, [])

  // Wire the account Vim toggle and lazy-loaded Vim keymap; Vim stays off
  // and unloaded until the user turns it on.
  const [vimMode, setVimMode] = useCodeVimMode()
  const commandContextRef = useLatestRef({ view, saveHold, save, dispatch })
  const vimHost = useMemo(
    () => ({
      command(cmd: string): boolean {
        const ctx = commandContextRef.current
        if (ctx.view.state !== 'editing') return false
        const { presses } = ctx.view
        if (cmd === 'w' && !ctx.saveHold && presses.includes('save')) {
          void ctx.save(false)
          return true
        }
        if (cmd === 'w!' && !ctx.saveHold && presses.includes('saveover')) {
          void ctx.save(true)
          return true
        }
        if (cmd === 'q!' && presses.includes('discard')) {
          ctx.dispatch({ type: 'discard' })
          return true
        }
        if (
          cmd === 'q' &&
          !ctx.view.draft.dirty &&
          presses.includes('discard')
        ) {
          ctx.dispatch({ type: 'discard' })
          return true
        }
        return false
      },
    }),
    [commandContextRef],
  )
  const { keymap: vimKeymap } = useLazyVimKeymap(vimMode, vimHost)

  return (
    <TextFileFrame
      view={view}
      path={path}
      readOnly={readOnly}
      line={line}
      saveHold={saveHold}
      description={description}
      renderBar={renderBar}
      dispatch={dispatch}
      onSave={(over) => void save(over)}
      retryRead={content.retry}
      readBack={() => {
        const root = rootHandle.value
        if (root && !signal.aborted) void readBack(root, 'back-reading')
      }}
      editorRef={editorRef}
      onEditorEdit={handleEditorEdit}
      keymap={vimKeymap}
      vimMode={vimMode}
      onToggleVimMode={setVimMode}
    />
  )
}

export interface TextFileFrameProps {
  view: TextFileView
  path: string
  readOnly?: string
  line?: number
  // saveHold says why the Space takes no save now. Save waits, the draft stays.
  saveHold?: string | null
  description?: string
  renderBar?: (presses: ReactNode) => ReactNode
  dispatch: (event: TextFileEvent) => void
  onSave: (over: boolean) => void
  retryRead: () => void
  readBack: () => void
  editorRef?: RefObject<Editor | null>
  onEditorEdit?: (editor: Editor) => void
  keymap?: (editor: Editor) => Keymap
  vimMode?: boolean
  onToggleVimMode?: (enabled: boolean) => void
}

/**
 * TextFileFrame draws a derived text file view: the presses in the bar and
 * the body under it. The viewer and its debug fixtures both draw through it.
 */
export function TextFileFrame({
  view,
  path,
  readOnly,
  line,
  saveHold,
  description,
  renderBar,
  dispatch,
  onSave,
  retryRead,
  readBack,
  editorRef,
  onEditorEdit,
  keymap,
  vimMode = false,
  onToggleVimMode,
}: TextFileFrameProps) {
  const [codeStatus, setCodeStatus] = useState<CodeViewStatus | null>(null)
  const hasCodeSurface =
    view.state === 'editing' ||
    (view.state === 'shown' && (view.preview !== null || view.text !== ''))
  const activeStatus = hasCodeSurface ? codeStatus : null
  const dirty = view.state === 'editing' && view.draft.dirty

  // Build bar presses and append the overflow Vim mode toggle for ViewerBar.
  const actions = buildPressActions(view, dirty, saveHold, dispatch, onSave)
  const barActions: ViewerBarAction[] = onToggleVimMode
    ? [
        ...actions,
        {
          id: 'vim-mode',
          label: vimMode ? 'Turn off Vim mode' : 'Turn on Vim mode',
          icon: <LuKeyboard />,
          fold: 'menu',
          onClick: () => onToggleVimMode(!vimMode),
        },
      ]
    : actions

  // Render the Spacewave bar header with dirty status and optional Vim mode badge.
  const note = barNote(view, dirty, saveHold, readOnly, description)
  const modeBadge =
    vimMode && activeStatus ? <VimModeBadge status={activeStatus} /> : undefined
  const head = renderBar ? (
    renderBar(<TextFilePresses actions={actions} badge={modeBadge} />)
  ) : (
    <ViewerBar
      icon={<LuFileText />}
      title={baseName(path)}
      state={modeBadge}
      description={note}
      actions={barActions}
    />
  )

  return (
    <div className="flex min-h-0 flex-1 flex-col">
      {head}
      <TextFileBody
        view={view}
        path={path}
        readOnly={readOnly}
        line={line}
        retryRead={retryRead}
        readBack={readBack}
        saveHold={saveHold}
        onSave={onSave}
        onTheirs={(show) => dispatch({ type: 'theirs', show })}
        editorRef={editorRef}
        onEditorEdit={onEditorEdit}
        keymap={keymap}
        status={activeStatus}
        onStatusChange={setCodeStatus}
      />
    </div>
  )
}

interface TextFileBodyProps {
  view: TextFileView
  path: string
  readOnly?: string
  line?: number
  retryRead: () => void
  readBack: () => void
  saveHold?: string | null
  onSave: (over: boolean) => void
  onTheirs: (show: boolean) => void
  editorRef?: RefObject<Editor | null>
  onEditorEdit?: (editor: Editor) => void
  keymap?: (editor: Editor) => Keymap
  status: CodeViewStatus | null
  onStatusChange: (status: CodeViewStatus) => void
}

/**
 * CodeSearchBar renders the Spacewave-styled in-viewer find bar when
 * PlainKeymap search is open, keeping Spacemacs spectrum colors scoped
 * strictly to the code surface below it.
 */
function CodeSearchBar({
  search,
  editorRef,
  viewRef,
}: {
  search: SearchStatus
  editorRef: RefObject<Editor | null>
  viewRef: RefObject<View | null>
}) {
  const inputRef = useRef<HTMLInputElement>(null)
  useEffect(() => {
    inputRef.current?.focus({ preventScroll: true })
  }, [])

  const plainKeymap = (): PlainKeymap | null => {
    const km = editorRef.current?.keymap
    return km instanceof PlainKeymap ? km : null
  }

  const countLabel = !search.query
    ? ''
    : search.total === 0
      ? 'No matches'
      : search.index >= 0
        ? `${search.index + 1} of ${search.total}`
        : `${search.total}+ matches`

  return (
    <search className={cn(rowClass, 'bg-background text-foreground')}>
      <LuSearch aria-hidden className="text-foreground-alt size-3.5 shrink-0" />
      <input
        ref={inputRef}
        type="search"
        aria-label="Find in file"
        placeholder="Find in file"
        value={search.query}
        onChange={(event) => plainKeymap()?.setSearch(event.target.value)}
        onKeyDown={(event) => {
          if (event.nativeEvent.isComposing) return
          if (event.key === 'Escape') {
            event.preventDefault()
            plainKeymap()?.closeSearch()
            viewRef.current?.focus()
          } else if (event.key === 'Enter') {
            event.preventDefault()
            plainKeymap()?.stepSearch(event.shiftKey ? -1 : 1)
          }
        }}
        className="text-foreground placeholder:text-foreground-alt/60 min-w-0 flex-1 bg-transparent text-xs focus-visible:outline-none"
      />
      {countLabel && (
        <span
          role="status"
          className="text-foreground-alt shrink-0 text-xs tabular-nums select-none"
        >
          {countLabel}
        </span>
      )}
      <Button
        type="button"
        variant="ghost"
        size="iconXs"
        aria-label="Previous match"
        disabled={search.total === 0}
        onMouseDown={(event) => event.preventDefault()}
        onClick={() => plainKeymap()?.stepSearch(-1)}
      >
        <LuChevronUp className="size-3.5" />
      </Button>
      <Button
        type="button"
        variant="ghost"
        size="iconXs"
        aria-label="Next match"
        disabled={search.total === 0}
        onMouseDown={(event) => event.preventDefault()}
        onClick={() => plainKeymap()?.stepSearch(1)}
      >
        <LuChevronDown className="size-3.5" />
      </Button>
      <Button
        type="button"
        variant="ghost"
        size="iconXs"
        aria-label="Close find"
        onClick={() => {
          plainKeymap()?.closeSearch()
          viewRef.current?.focus()
        }}
      >
        <LuX className="size-3.5" />
      </Button>
    </search>
  )
}

/**
 * TheirsRow tells the person the viewer is reading the version that refused
 * their save. When that read failed or still showed the version the save
 * expected, Read again runs it once more.
 */
function TheirsRow({
  back,
  readBack,
}: {
  back: BackRead
  readBack: () => void
}) {
  if (back.state === 'reading') {
    return (
      <p role="status" className={cn(rowClass, 'text-foreground-alt')}>
        Reading their version.
      </p>
    )
  }
  const error = back.state === 'failed' ? `: ${back.error}` : ''
  return (
    <ViewerStatus
      state="failed"
      message={`Could not read their version${error}.`}
      retry={readBack}
      retryLabel="Read again"
    />
  )
}

/** TextFileBody draws the file, or its draft with the notices above it. */
function TextFileBody({ view, ...props }: TextFileBodyProps) {
  if (view.state === 'editing') return <DraftBody view={view} {...props} />
  return <ReadBody view={view} {...props} />
}

/** ReadBody draws the file as the read brings it, with no draft open. */
function ReadBody({
  view,
  path,
  readOnly,
  line,
  retryRead,
  keymap,
  status,
  onStatusChange,
}: Omit<TextFileBodyProps, 'view'> & {
  view: Exclude<TextFileView, { state: 'editing' }>
}) {
  const language = useMemo(() => languages.forPath(path), [path])
  const readEditorRef = useRef<Editor | null>(null)
  const readViewRef = useRef<View | null>(null)

  if (view.state === 'waiting') {
    return (
      <>
        <UnixFSOfflineNote />
        <ViewerStatus state="waiting" what="the file" rows={0} />
      </>
    )
  }
  if (view.state === 'failed') {
    return (
      <>
        <UnixFSOfflineNote />
        <ViewerStatus
          state="failed"
          message={`Could not read the file: ${view.error.message}`}
          retry={retryRead}
        />
      </>
    )
  }
  if (!view.preview && view.text === '') {
    return (
      <ViewerStatus
        state="empty"
        icon={<LuFileText />}
        message={
          readOnly ? 'Empty file.' : 'Empty file. Press Edit to write in it.'
        }
      />
    )
  }
  return (
    <>
      {view.preview && (
        <p className={cn(rowClass, 'text-foreground-alt')}>
          {previewNote[view.preview]}
        </p>
      )}
      {!view.preview && view.rereading && (
        <p role="status" className={cn(rowClass, 'text-foreground-alt')}>
          Reading the file again
        </p>
      )}
      {status?.search && (
        <CodeSearchBar
          search={status.search}
          editorRef={readEditorRef}
          viewRef={readViewRef}
        />
      )}
      <FocusContextProvider
        focusContext={CommandFocusContext.EDITOR}
        className="flex min-h-0 flex-1 flex-col"
      >
        <CodeView
          text={view.text}
          language={language}
          readOnly
          wrap
          highlightLine={line}
          keymap={keymap}
          onStatusChange={onStatusChange}
          editorRef={readEditorRef}
          viewRef={readViewRef}
        />
      </FocusContextProvider>
    </>
  )
}

/** DraftNotices draws read, save, refusal, and concurrent-writer notices above the draft. */
function DraftNotices({
  view,
  retryRead,
  readBack,
  saveHold,
  onSave,
  onTheirs,
}: {
  view: Extract<TextFileView, { state: 'editing' }>
  retryRead: () => void
  readBack: () => void
  saveHold?: string | null
  onSave: (over: boolean) => void
  onTheirs: (show: boolean) => void
}) {
  const { draft, changed, readError, theirsRead } = view
  const over = changed !== null
  const theirText = changed?.text ?? null

  return (
    <div className="max-h-60 shrink-0 overflow-y-auto">
      {readError && (
        <>
          <UnixFSOfflineNote />
          <ViewerStatus
            state="failed"
            message={`Could not read the file: ${readError.message}. Your edits are still here.`}
            retry={retryRead}
          />
        </>
      )}
      {draft.error && !draft.saving && (
        <ViewerStatus
          state="failed"
          message={`Not saved: ${draft.error}. Your edits are still here.`}
          retry={saveHold ? undefined : () => onSave(over)}
          retryLabel={over ? 'Save over theirs' : 'Retry'}
        />
      )}
      {theirsRead && <TheirsRow back={theirsRead} readBack={readBack} />}
      {draft.retouched && !over && (
        <p role="status" className={cn(rowClass, 'text-foreground-alt')}>
          Another writer changed this file, but not its text, so Spacewave
          didn’t save your edits. Save again to write them.
        </p>
      )}
      {over && (
        <div
          role="alert"
          className={cn(rowClass, 'bg-warning/8 text-foreground')}
        >
          <span className="max-w-prose min-w-0 flex-1 leading-snug">
            Another writer saved this file after you began editing.
          </span>
          {theirText !== null && (
            <Button
              variant="outline"
              size="xs"
              className="shrink-0"
              disabled={!!draft.saving}
              onClick={() => onTheirs(!draft.theirs)}
            >
              {draft.theirs ? 'Back to my edits' : 'Show theirs'}
            </Button>
          )}
        </div>
      )}
    </div>
  )
}

/**
 * DraftBody draws an open draft. The draft stays mounted in its CodeView
 * through every read, save failure, refusal, and Show theirs toggle so cursor
 * position, scroll offset, and undo history stay intact.
 */
function DraftBody({
  view,
  path,
  retryRead,
  readBack,
  saveHold,
  onSave,
  onTheirs,
  editorRef,
  onEditorEdit,
  keymap,
  status,
  onStatusChange,
}: Omit<TextFileBodyProps, 'view'> & {
  view: Extract<TextFileView, { state: 'editing' }>
}) {
  const language = useMemo(() => languages.forPath(path), [path])
  const fallbackEditorRef = useRef<Editor | null>(null)
  const activeEditorRef = editorRef ?? fallbackEditorRef
  const draftViewRef = useRef<View | null>(null)
  const { draft, changed } = view
  const theirText = changed?.text ?? null
  const showTheirs = draft.theirs && theirText !== null

  return (
    <div className="flex min-h-0 flex-1 flex-col overflow-hidden">
      <DraftNotices
        view={view}
        retryRead={retryRead}
        readBack={readBack}
        saveHold={saveHold}
        onSave={onSave}
        onTheirs={onTheirs}
      />

      {!showTheirs && status?.search && (
        <CodeSearchBar
          search={status.search}
          editorRef={activeEditorRef}
          viewRef={draftViewRef}
        />
      )}

      <FocusContextProvider
        focusContext={CommandFocusContext.EDITOR}
        className="relative flex min-h-11 min-w-0 flex-1 flex-col"
      >
        {showTheirs && (
          <div className="flex min-h-0 flex-1 flex-col">
            <CodeView
              text={theirText}
              language={language}
              readOnly
              wrap
              ariaLabel="Their version"
              keymap={keymap}
            />
          </div>
        )}
        <div
          aria-hidden={showTheirs || undefined}
          inert={showTheirs || undefined}
          className={cn(
            'min-h-0 flex-1',
            showTheirs
              ? 'pointer-events-none invisible absolute inset-0'
              : 'flex flex-col',
          )}
        >
          <CodeView
            text={draft.from.text}
            language={language}
            readOnly={!!draft.saving}
            wrap
            keymap={keymap}
            onEdit={onEditorEdit}
            onStatusChange={onStatusChange}
            editorRef={activeEditorRef}
            viewRef={draftViewRef}
          />
        </div>
      </FocusContextProvider>
    </div>
  )
}
