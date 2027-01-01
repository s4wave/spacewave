import {
  Component,
  useLayoutEffect,
  useMemo,
  useRef,
  type ErrorInfo,
  type ReactNode,
} from 'react'
import { LuCode, LuPenLine } from 'react-icons/lu'

import type { Resource } from '@aptre/bldr-sdk/hooks/useResource.js'
import type { IWorldState } from '@s4wave/sdk/world/world-state.js'
import { parseObjectUri } from '@s4wave/sdk/space/object-uri.js'
import {
  useUnixFSRootHandle,
  useUnixFSTextFile,
} from '@s4wave/web/hooks/useUnixFSHandle.js'
import { ViewerStatus } from '@s4wave/web/object/ViewerStatus.js'
import { cn } from '@s4wave/web/style/utils.js'

import FrontmatterDisplay from './FrontmatterDisplay.js'
import LexicalEditor from './LexicalEditor.js'
import { moveIndex } from './line-merge.js'
import NoteConflict from './NoteConflict.js'
import { getNoteFileFormat, stripNoteFileExtension } from './note-files.js'
import type { NoteSaveState } from './note-session.js'
import { useNoteWrite } from './useNoteWrite.js'
import type { parseNote } from './frontmatter.js'

interface NoteContentViewProps {
  worldState: Resource<IWorldState>
  sourceRef: string
  noteName: string
  editing: boolean
  onToggleEdit: () => void
  onFilterTag?: (tag: string | undefined) => void
  onFilterStatus?: (status: string | undefined) => void
  onContentSaved?: () => void
}

interface SaveStatusProps {
  state: NoteSaveState
  error: string
  onRetry: () => void
}

// SaveStatus presents note write progress and the explicit failure action.
// NoteConflict presents a conflict.
function SaveStatus({ state, error, onRetry }: SaveStatusProps) {
  if (state === 'idle' || state === 'conflict') return null
  if (state === 'failed') {
    return (
      <div
        className="border-destructive/30 text-destructive flex min-w-0 flex-wrap items-center gap-2 border-b px-3 py-1 text-xs"
        role="alert"
      >
        <span className="min-w-0 flex-1 break-words">
          Failed to save note: {error}
        </span>
        <button
          type="button"
          className="border-destructive/40 min-h-11 min-w-11 shrink-0 rounded border px-2 py-0.5 font-medium md:pointer-fine:min-h-0 md:pointer-fine:min-w-0"
          onClick={onRetry}
        >
          Retry
        </button>
      </div>
    )
  }
  return (
    <div
      className={cn(
        'border-border border-b px-3 py-1 text-xs',
        state === 'saved' ? 'text-success' : 'text-muted-foreground',
      )}
      role="status"
      aria-live="polite"
    >
      {state === 'saving' ? 'Saving…' : 'Saved'}
    </div>
  )
}

interface NoteReadErrorProps {
  error: Error
  onRetry: () => void
}

// NoteReadError presents a failed note read and its Resource retry action.
function NoteReadError({ error, onRetry }: NoteReadErrorProps) {
  return (
    <div
      className="text-destructive flex h-full flex-col items-center justify-center gap-2 p-4 text-xs"
      role="alert"
    >
      <span>Failed to load note</span>
      <span className="text-foreground-alt/60 text-xs break-all">
        {error.message}
      </span>
      <button
        type="button"
        className="border-border text-foreground min-h-11 min-w-11 rounded border px-2 py-1 font-medium md:pointer-fine:min-h-0 md:pointer-fine:min-w-0"
        onClick={onRetry}
      >
        Retry
      </button>
    </div>
  )
}

interface SourceEditorProps {
  value: string
  onChange: (content: string) => void
  onBlur: () => void
}

// SourceEditor presents the raw note body with an explicit accessible name.
function SourceEditor({ value, onChange, onBlur }: SourceEditorProps) {
  // Track the text and cursor as the person last left them.
  const inputRef = useRef<HTMLTextAreaElement>(null)
  const typed = useRef({ value, start: 0, end: 0 })
  const track = (input: HTMLTextAreaElement) => {
    typed.current = {
      value: input.value,
      start: input.selectionStart,
      end: input.selectionEnd,
    }
  }

  // A text the person did not type sends the cursor to the end, so put it back
  // beside the same text.
  useLayoutEffect(() => {
    const input = inputRef.current
    const before = typed.current
    if (!input || before.value === value) return
    if (document.activeElement === input) {
      input.setSelectionRange(
        moveIndex(before.value, value, before.start),
        moveIndex(before.value, value, before.end),
      )
    }
    track(input)
  }, [value])

  return (
    <div className="flex-1 overflow-auto">
      <textarea
        ref={inputRef}
        aria-label="Note source"
        className="bg-background-primary text-editor-foreground focus-visible:ring-brand h-full w-full resize-none border-none p-4 font-mono text-xs outline-none focus-visible:ring-2 focus-visible:ring-inset"
        value={value}
        onChange={(event) => {
          track(event.target)
          onChange(event.target.value)
        }}
        onSelect={(event) => track(event.currentTarget)}
        onBlur={onBlur}
      />
    </div>
  )
}

interface NoteHeaderProps {
  noteName: string
  editing: boolean
  disabled: boolean
  onToggle: () => void
  onTogglePointerDown: () => void
}

// NoteHeader presents the note title and editor-mode action.
function NoteHeader({
  noteName,
  editing,
  disabled,
  onToggle,
  onTogglePointerDown,
}: NoteHeaderProps) {
  return (
    <div className="border-border flex min-h-11 min-w-0 items-center justify-between gap-2 border-b px-3 py-1.5 md:pointer-fine:min-h-0">
      <span className="min-w-0 truncate text-xs font-medium">
        {stripNoteFileExtension(noteName.split('/').pop() ?? noteName)}
      </span>
      <button
        type="button"
        className={cn(
          'flex min-h-11 shrink-0 items-center gap-1 rounded px-2 text-xs md:pointer-fine:min-h-0 md:pointer-fine:py-0.5',
          'hover:bg-list-hover-background focus-visible:ring-brand focus-visible:ring-2',
          editing ? 'text-brand' : 'text-foreground-alt',
        )}
        onClick={onToggle}
        onPointerDown={onTogglePointerDown}
        disabled={disabled}
        data-testid="notes-source-toggle"
        title={editing ? 'Switch to WYSIWYG' : 'Switch to source'}
      >
        {editing ? (
          <>
            <LuPenLine className="size-3" />
            WYSIWYG
          </>
        ) : (
          <>
            <LuCode className="size-3" />
            Source
          </>
        )}
      </button>
    </div>
  )
}

interface NoteBodyProps {
  editing: boolean
  sourceContent: string
  onSourceChange: (content: string) => void
  onSourceBlur: () => void
  noteFormat: ReturnType<typeof getNoteFileFormat>
  parsedNote: ReturnType<typeof parseNote> | null
  editorContent: string
  composerKey: string
  load: number
  onSave: (content: string) => Promise<void>
  onDraftChange: (content: string | null) => void
  onFilterTag?: (tag: string | undefined) => void
  onFilterStatus?: (status: string | undefined) => void
}

// NoteBody presents source or WYSIWYG editing for the selected note.
function NoteBody({
  editing,
  sourceContent,
  onSourceChange,
  onSourceBlur,
  noteFormat,
  parsedNote,
  editorContent,
  composerKey,
  load,
  onSave,
  onDraftChange,
  onFilterTag,
  onFilterStatus,
}: NoteBodyProps) {
  if (editing) {
    return (
      <SourceEditor
        value={sourceContent}
        onChange={onSourceChange}
        onBlur={onSourceBlur}
      />
    )
  }
  return (
    <>
      {noteFormat === 'markdown' && parsedNote && (
        <FrontmatterDisplay
          frontmatter={parsedNote.frontmatter}
          onTagClick={onFilterTag}
          onStatusClick={onFilterStatus}
        />
      )}
      <div className="flex flex-1 flex-col overflow-hidden">
        <LexicalEditor
          content={editorContent}
          format={noteFormat ?? 'markdown'}
          onSave={onSave}
          onDraftChange={onDraftChange}
          composerKey={composerKey}
          load={load}
        />
      </div>
    </>
  )
}

interface NoteFileViewProps extends Omit<NoteContentViewProps, 'sourceRef'> {
  objectKey: string
  filePath: string
}

interface NoteErrorBoundaryProps {
  noteName: string
  children: ReactNode
}

/** NoteErrorBoundary contains note parsing and editor failures within one file view. */
class NoteErrorBoundary extends Component<
  NoteErrorBoundaryProps,
  { failed: boolean }
> {
  state = { failed: false }

  /** getDerivedStateFromError replaces only the selected note's content. */
  static getDerivedStateFromError() {
    return { failed: true }
  }

  /** componentDidCatch keeps parser details in the developer console. */
  componentDidCatch(error: Error, info: ErrorInfo) {
    console.error('Failed to open note', this.props.noteName, error, info)
  }

  /** render leaves notebook navigation available after a note fails. */
  render() {
    if (!this.state.failed) {
      return this.props.children
    }
    return (
      <div className="flex h-full flex-col" data-testid="notes-content-view">
        <div className="border-border truncate border-b px-3 py-1.5 text-xs font-medium">
          {stripNoteFileExtension(
            this.props.noteName.split('/').pop() ?? this.props.noteName,
          )}
        </div>
        <div
          className="text-destructive flex h-full items-center justify-center p-4 text-xs"
          role="alert"
        >
          Could not open this note. Select another note.
        </div>
      </div>
    )
  }
}

/**
 * NoteFileView displays one note file. Its write state belongs to that file,
 * so NoteContentView keys its boundary by object key and file path.
 */
function NoteFileView({
  worldState,
  objectKey,
  filePath,
  noteName,
  editing,
  onToggleEdit,
  onFilterTag,
  onFilterStatus,
  onContentSaved,
}: NoteFileViewProps) {
  // Resolve the format for the selected file.
  const noteFormat = getNoteFileFormat(noteName) ?? 'markdown'

  // Follow the selected file and attach its editing session.
  const rootHandle = useUnixFSRootHandle(worldState, objectKey)
  const file = useUnixFSTextFile(rootHandle, noteName ? filePath : '')
  const noteWrite = useNoteWrite({
    rootHandle,
    filePath,
    file: file.value,
    editing,
    noteFormat,
    onToggleEdit,
    onContentSaved,
  })

  // Keep an empty selection separate from file loading.
  if (!noteName) {
    return (
      <div className="text-muted-foreground flex h-full items-center justify-center text-xs">
        Select a note to view
      </div>
    )
  }

  // Show the first read, retryable through its resource when it fails. A later
  // read that waits or fails leaves the open editor and its draft in place.
  if (!noteWrite.loaded) {
    if (file.error) {
      return <NoteReadError error={file.error} onRetry={file.retry} />
    }
    return <ViewerStatus state="waiting" what="the note" rows={0} />
  }

  return (
    <div className="flex h-full flex-col" data-testid="notes-content-view">
      <NoteHeader
        noteName={noteName}
        editing={editing}
        disabled={noteWrite.sourceSaving || !rootHandle.value}
        onToggle={noteWrite.handleToggle}
        onTogglePointerDown={noteWrite.handleTogglePointerDown}
      />
      <SaveStatus
        state={noteWrite.saveState}
        error={noteWrite.error}
        onRetry={noteWrite.handleRetrySave}
      />
      {noteWrite.saveState === 'conflict' && noteWrite.theirs && (
        <NoteConflict
          mine={noteWrite.text}
          theirs={noteWrite.theirs}
          error={noteWrite.error}
          onKeepBoth={noteWrite.handleKeepBoth}
          onUseTheirs={noteWrite.handleUseTheirs}
          onKeepMine={noteWrite.handleKeepMine}
        />
      )}
      <NoteBody
        editing={editing}
        sourceContent={noteWrite.text}
        onSourceChange={noteWrite.handleSourceChange}
        onSourceBlur={noteWrite.handleSourceBlur}
        noteFormat={noteFormat}
        parsedNote={noteWrite.parsedNote}
        editorContent={noteWrite.editorContent}
        composerKey={`${filePath}:${noteFormat}`}
        load={noteWrite.load}
        onSave={noteWrite.handleWysiwygSave}
        onDraftChange={noteWrite.handleWysiwygDraftChange}
        onFilterTag={onFilterTag}
        onFilterStatus={onFilterStatus}
      />
    </div>
  )
}

/** NoteContentView displays a note with WYSIWYG (Lexical) or source (textarea) mode. */
function NoteContentView({ sourceRef, ...props }: NoteContentViewProps) {
  const parsed = useMemo(() => parseObjectUri(sourceRef), [sourceRef])
  const filePath = parsed.path
    ? `${parsed.path}/${props.noteName}`
    : props.noteName

  return (
    <NoteErrorBoundary
      key={`${parsed.objectKey}:${filePath}`}
      noteName={props.noteName}
    >
      <NoteFileView
        objectKey={parsed.objectKey}
        filePath={filePath}
        {...props}
      />
    </NoteErrorBoundary>
  )
}

export default NoteContentView
