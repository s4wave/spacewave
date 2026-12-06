/* eslint-disable react-doctor/no-giant-component */
import { useCallback, useMemo, useRef, useState, type ReactNode } from 'react'
import Markdown from 'markdown-to-jsx'
import {
  LuBookOpen,
  LuFile,
  LuMenu,
  LuPenLine,
  LuPlus,
  LuSearch,
  LuX,
} from 'react-icons/lu'

import { useAbortSignal } from '@aptre/bldr-react'
import { useResource } from '@aptre/bldr-sdk/hooks/useResource.js'
import '@s4wave/app/docs/docs-prose.css'
import {
  Sheet,
  SheetClose,
  SheetContent,
  SheetTitle,
  SheetTrigger,
} from '@s4wave/web/ui/sheet.js'
import { useSaveHold } from '@s4wave/app/sobject/space-replay.js'
import { Documentation } from '@s4wave/sdk/docs/docs.pb.js'
import { MknodType } from '@s4wave/sdk/unixfs/index.js'
import { keyToIRI, iriToKey } from '@s4wave/sdk/world/graph-utils.js'
import type { IWorldState } from '@s4wave/sdk/world/world-state.js'

import type { ObjectViewerComponentProps } from '@s4wave/web/object/object.js'
import { getObjectKey } from '@s4wave/web/object/object.js'
import { useForgeBlockData } from '@s4wave/web/forge/useForgeBlockData.js'
import {
  useUnixFSRootHandle,
  useUnixFSHandle,
  useUnixFSHandleEntries,
  useUnixFSHandleTextContent,
} from '@s4wave/web/hooks/useUnixFSHandle.js'
import { useStateAtom, useStateNamespace } from '@s4wave/web/state/index.js'
import { toast } from '@s4wave/web/ui/toaster.js'
import { cn } from '@s4wave/web/style/utils.js'
import { ViewerBar } from '@s4wave/web/object/ViewerBar.js'
import {
  resourceStatus,
  ViewerStatus,
  type ViewerStatusProps,
} from '@s4wave/web/object/ViewerStatus.js'

import { docsMarkdownOverrides } from './markdown-overrides.js'
import { DocumentationTypeID } from '@s4wave/sdk/docs/docs_typeid.pb.js'

// DOC_SOURCE_PREDICATE is the graph predicate linking documentation to its
// UnixFS source.
const DOC_SOURCE_PREDICATE = '<doc/source>'

type DocHandle = NonNullable<ReturnType<typeof useUnixFSRootHandle>['value']>
type DocEntry = NonNullable<
  ReturnType<typeof useUnixFSHandleEntries>['value']
>[number]
type DocTextResource = ReturnType<typeof useUnixFSHandleTextContent>

/**
 * useDocSource resolves the doc/source graph edge to the linked UnixFS object
 * key. Its value is null while resolving or when nothing is linked.
 */
function useDocSource(
  worldState: ObjectViewerComponentProps['worldState'],
  objectKey: string,
) {
  const linkedSource = useResource(
    worldState,
    async (world: IWorldState, signal: AbortSignal) => {
      if (!world) return null
      const iri = keyToIRI(objectKey)
      const result = await world.lookupGraphQuads(
        iri,
        DOC_SOURCE_PREDICATE,
        undefined,
        undefined,
        1,
        signal,
      )
      const quads = result.quads ?? []
      if (quads.length === 0 || !quads[0].obj) return null
      return iriToKey(quads[0].obj)
    },
    [objectKey],
  )

  return linkedSource
}

/**
 * createUntitledPage creates the next free untitled page, writes its title,
 * and returns its name. A page created whose title then failed to write stays
 * empty: createUntitledPage throws UntitledPageEmptyError with the page's name,
 * so the caller says what exists.
 */
async function createUntitledPage(
  handle: DocHandle,
  mdEntries: DocEntry[],
): Promise<string> {
  const existing = new Set(mdEntries.map((e) => e.name))
  let name = 'untitled.md'
  let counter = 1
  while (existing.has(name)) {
    name = `untitled-${counter}.md`
    counter++
  }

  await handle.mknod([name], MknodType.FILE)
  const title = name.replace(/\.md$/, '')
  const encoded = new TextEncoder().encode(`# ${title}\n`)
  try {
    const child = await handle.lookup(name)
    try {
      await child.writeAt(0n, encoded)
      await child.sync()
    } finally {
      child.release()
    }
  } catch {
    throw new UntitledPageEmptyError(name)
  }
  return name
}

// UntitledPageEmptyError identifies a page created by createUntitledPage
// whose title failed to write.
class UntitledPageEmptyError extends Error {
  constructor(public readonly page: string) {
    super(`${page} was created empty`)
  }
}

/**
 * useDocPage tracks the selected page and its edit session. The selected page
 * and editing mode persist in the viewer's state namespace.
 */
export function useDocPage(
  ns: ReturnType<typeof useStateNamespace>,
  rootHandle: ReturnType<typeof useUnixFSRootHandle>,
) {
  const [selectedPage, setSelectedPage] = useStateAtom<string>(
    ns,
    'selectedPage',
    '',
  )
  const [editing, setEditing] = useStateAtom<boolean>(ns, 'editing', false)
  const [editContent, setEditContent] = useState<string | null>(null)
  const fileHandle = useUnixFSHandle(rootHandle, selectedPage)
  const textResource = useUnixFSHandleTextContent(fileHandle)
  const saveHold = useSaveHold()
  // closed is aborted once the viewer unmounts. saving is set while a save is
  // in flight, so a second press sends no second write for the same draft.
  const closed = useAbortSignal([])
  const saving = useRef(false)

  const selectPage = useCallback(
    (name: string) => {
      setSelectedPage(name)
      setEditing(false)
      setEditContent(null)
    },
    [setSelectedPage, setEditing],
  )

  const toggleEdit = useCallback(async () => {
    if (!editing) {
      setEditContent(textResource.value ?? '')
      setEditing(true)
      return
    }
    // Keep editing while the Space takes no writes, so the edits stay.
    if (editContent !== null && saveHold) {
      toast.info(saveHold)
      return
    }
    // Save on exit from edit mode, and keep editing if the save fails: the
    // Space's replay may enter a wait between this check and the commit.
    // Hold the file and the root above it until the Space decides the save.
    // The save waits while the Space opens, so closing the viewer neither drops
    // the save nor releases the file and root handles. A closed viewer shows a
    // failure in a toast.
    const root = rootHandle.value
    const handle = fileHandle.value
    if (editContent !== null && root && handle) {
      if (saving.current || root.released || handle.released) return
      saving.current = true
      const heldRoot = root.hold()
      const held = handle.hold()
      const encoded = new TextEncoder().encode(editContent)
      try {
        await held.writeAt(0n, encoded)
        await held.truncate(BigInt(encoded.byteLength))
        await held.sync()
      } catch {
        toast.error(
          closed.aborted
            ? `Your edits to ${selectedPage} were not saved.`
            : 'Not saved. Your edits are still here.',
        )
        return
      } finally {
        held.release()
        heldRoot.release()
        saving.current = false
      }
    }
    setEditContent(null)
    setEditing(false)
  }, [
    editing,
    editContent,
    saveHold,
    closed,
    selectedPage,
    rootHandle.value,
    fileHandle.value,
    textResource.value,
    setEditing,
  ])

  const cancelEdit = useCallback(() => {
    setEditContent(null)
    setEditing(false)
  }, [setEditing])

  return {
    selectedPage,
    editing,
    editContent,
    setEditContent,
    textResource,
    selectPage,
    toggleEdit,
    cancelEdit,
  }
}

/**
 * DocPlaceholder shows the documentation title bar over a single centered body.
 */
function DocPlaceholder({
  title,
  status,
}: {
  title: string
  status: ViewerStatusProps
}) {
  return (
    <div className="bg-background-primary viewer-pane flex h-full w-full flex-col">
      <ViewerBar icon={<LuBookOpen />} title={title} />
      <div className="min-h-0 flex-1">
        <ViewerStatus {...status} />
      </div>
    </div>
  )
}

interface DocSidebarBodyProps {
  searchQuery: string
  onSearchChange: (query: string) => void
  mdEntries: DocEntry[]
  selectedPage: string
  onSelectPage: (name: string) => void
  onCreatePage: () => void
}

/**
 * DocSidebarBody is the search, create, and page listing shared by the rail and
 * the drawer.
 */
function DocSidebarBody({
  searchQuery,
  onSearchChange,
  mdEntries,
  selectedPage,
  onSelectPage,
  onCreatePage,
}: DocSidebarBodyProps) {
  const lower = searchQuery.toLowerCase()
  const filteredEntries = searchQuery
    ? mdEntries.filter((entry) => entry.name.toLowerCase().includes(lower))
    : mdEntries

  return (
    <>
      {/* Search and create */}
      <div className="border-border flex items-center gap-1 border-b px-2 py-1.5">
        <div className="bg-muted flex flex-1 items-center gap-1.5 rounded px-2 py-1">
          <LuSearch className="text-muted-foreground size-3 shrink-0" />
          <input
            aria-label="Search pages"
            type="text"
            placeholder="Search pages…"
            value={searchQuery}
            onChange={(e) => onSearchChange(e.target.value)}
            className="text-foreground placeholder:text-muted-foreground w-full border-none bg-transparent text-xs outline-none"
          />
        </div>
        <button
          type="button"
          className="text-foreground-alt hover:bg-list-hover-background hover:text-foreground flex items-center justify-center rounded p-1.5"
          onClick={onCreatePage}
          title="New page"
        >
          <LuPlus className="size-3.5" />
        </button>
      </div>

      {/* File listing */}
      <div className="flex-1 overflow-y-auto">
        {filteredEntries.length === 0 ? (
          <div className="text-muted-foreground flex flex-col items-center justify-center gap-3 p-6 text-center">
            {mdEntries.length === 0 ? (
              <>
                <span className="text-xs">No pages yet</span>
                <button
                  type="button"
                  className="bg-brand text-brand-foreground rounded-md px-3 py-1.5 text-xs font-medium hover:opacity-90"
                  onClick={onCreatePage}
                >
                  Create first page
                </button>
              </>
            ) : (
              <span className="text-xs">No matching pages</span>
            )}
          </div>
        ) : (
          filteredEntries.map((entry) => (
            <button
              key={entry.name}
              type="button"
              className={cn(
                'flex w-full items-center gap-2 px-3 py-2 text-left text-xs',
                'hover:bg-list-hover-background',
                selectedPage === entry.name &&
                  'bg-list-active-selection-background text-list-active-selection-foreground',
              )}
              onClick={() => onSelectPage(entry.name)}
            >
              <LuFile className="size-3 shrink-0" />
              <span className="truncate">
                {entry.name.replace(/\.md$/, '')}
              </span>
            </button>
          ))
        )}
      </div>
    </>
  )
}

interface DocNavDrawerProps {
  title: string
  open: boolean
  onOpenChange: (open: boolean) => void
  portalContainer: HTMLDivElement | null
  children: ReactNode
}

/**
 * DocNavDrawer is the narrow-width page drawer, scoped to the viewer's pane.
 */
function DocNavDrawer({
  title,
  open,
  onOpenChange,
  portalContainer,
  children,
}: DocNavDrawerProps) {
  return (
    <Sheet open={open} onOpenChange={onOpenChange}>
      <div className="border-foreground/8 flex h-9 shrink-0 items-center gap-2 border-b px-3 @lg:hidden">
        <SheetTrigger asChild>
          <button
            type="button"
            aria-label="Open documentation pages"
            className="text-foreground-alt hover:bg-list-hover-background hover:text-foreground -ml-1 flex items-center justify-center rounded p-1.5"
          >
            <LuMenu className="size-4" />
          </button>
        </SheetTrigger>
        <LuBookOpen className="text-foreground size-4 shrink-0" />
        <span className="text-foreground truncate text-sm font-semibold tracking-tight">
          {title}
        </span>
      </div>
      <SheetContent
        side="left"
        position="absolute"
        portalContainer={portalContainer}
        showCloseButton={false}
        variant="docs"
        className="w-60 max-w-(--max-width-content)"
      >
        <div className="flex min-h-0 flex-1 flex-col">
          <div className="border-foreground/8 flex items-center justify-between border-b px-3 py-2.5">
            <SheetTitle variant="docs">
              <LuBookOpen className="size-4 shrink-0" />
              {title}
            </SheetTitle>
            <SheetClose asChild>
              <button
                type="button"
                aria-label="Close documentation pages"
                className="text-foreground-alt hover:text-foreground rounded-md p-1.5 transition-colors"
              >
                <LuX className="size-4" />
              </button>
            </SheetClose>
          </div>
          {children}
        </div>
      </SheetContent>
    </Sheet>
  )
}

interface DocPageBodyProps {
  textResource: DocTextResource
  editing: boolean
  editContent: string | null
  onEditContentChange: (content: string) => void
}

/**
 * DocPageBody renders the page as loading, an error, the editor, or markdown.
 */
function DocPageBody({
  textResource,
  editing,
  editContent,
  onEditContentChange,
}: DocPageBodyProps) {
  const status = resourceStatus('the page', textResource)
  if (status) {
    return (
      <div className="min-h-0 flex-1">
        <ViewerStatus {...status} />
      </div>
    )
  }
  if (editing) {
    return (
      <div className="flex-1 overflow-auto">
        <textarea
          aria-label="Document content"
          className="bg-background-primary text-editor-foreground h-full w-full resize-none border-none p-4 font-mono text-xs outline-none"
          value={editContent ?? textResource.value ?? ''}
          onChange={(e) => onEditContentChange(e.target.value)}
        />
      </div>
    )
  }
  return (
    <div className="flex-1 overflow-auto p-4">
      <div className="docs-prose">
        <Markdown options={docsMarkdownOverrides}>
          {textResource.value ?? ''}
        </Markdown>
      </div>
    </div>
  )
}

interface DocContentProps extends DocPageBodyProps {
  selectedPage: string
  onToggleEdit: () => void
  onCancelEdit: () => void
}

/**
 * DocContent shows the selected page with its edit controls, or a prompt to
 * pick one.
 */
function DocContent({
  selectedPage,
  onToggleEdit,
  onCancelEdit,
  ...body
}: DocContentProps) {
  const { editing } = body
  if (!selectedPage) {
    return (
      <div className="text-muted-foreground flex flex-1 items-center justify-center text-xs">
        Select a page to view
      </div>
    )
  }

  return (
    <>
      {/* Content header */}
      <div className="border-border flex items-center justify-between border-b px-3 py-1.5">
        <span className="text-xs font-medium">
          {selectedPage.replace(/\.md$/, '')}
        </span>
        <div className="flex items-center gap-1">
          {editing && (
            <button
              type="button"
              className="text-foreground-alt hover:bg-list-hover-background flex items-center gap-1 rounded px-2 py-0.5 text-xs"
              onClick={onCancelEdit}
              title="Cancel editing"
            >
              <LuX className="size-3" />
              Cancel
            </button>
          )}
          <button
            type="button"
            className={cn(
              'flex items-center gap-1 rounded px-2 py-0.5 text-xs',
              'hover:bg-list-hover-background',
              editing ? 'text-brand' : 'text-foreground-alt',
            )}
            onClick={onToggleEdit}
            title={editing ? 'Save and preview' : 'Edit page'}
          >
            <LuPenLine className="size-3" />
            {editing ? 'Save' : 'Edit'}
          </button>
        </div>
      </div>

      <DocPageBody {...body} />
    </>
  )
}

// DocumentationViewer displays a Documentation world object with a file sidebar
// and markdown content viewer.
export function DocumentationViewer({
  objectInfo,
  worldState,
  objectState,
}: ObjectViewerComponentProps) {
  const objectKey = getObjectKey(objectInfo)
  const ns = useStateNamespace(['docs', objectKey])
  const doc = useForgeBlockData(objectState, DocumentationTypeID, Documentation)
  const linkedSource = useDocSource(worldState, objectKey)
  const sourceKey = linkedSource.value ?? ''

  // Access the UnixFS root and list directory entries.
  const rootHandle = useUnixFSRootHandle(worldState, sourceKey)
  const entries = useUnixFSHandleEntries(rootHandle, {
    enabled: !!sourceKey,
  })

  // Filter to .md files only.
  const mdEntries = useMemo(() => {
    if (!entries.value) return []
    return entries.value.filter(
      (entry) => !entry.isDir && entry.name.endsWith('.md'),
    )
  }, [entries.value])

  const page = useDocPage(ns, rootHandle)
  const { selectPage } = page
  const [searchQuery, setSearchQuery] = useState('')

  // Narrow-width navigation drawer state. portalContainer scopes the drawer
  // overlay to this viewer so the overlay stays inside a resizable pane.
  const [navOpen, setNavOpen] = useState(false)
  const [portalContainer, setPortalContainer] = useState<HTMLDivElement | null>(
    null,
  )

  // Selecting or creating a page closes the drawer. On desktop the drawer is
  // already closed so the call is a no-op.
  const handleSelectPage = useCallback(
    (name: string) => {
      setNavOpen(false)
      selectPage(name)
    },
    [selectPage],
  )

  const saveHold = useSaveHold()
  const handleCreatePage = useCallback(async () => {
    setNavOpen(false)
    if (saveHold) {
      toast.info(saveHold)
      return
    }
    const handle = rootHandle.value
    if (!handle) return
    try {
      selectPage(await createUntitledPage(handle, mdEntries))
    } catch (err) {
      if (!(err instanceof UntitledPageEmptyError)) {
        toast.error('The page was not created.')
        return
      }
      toast.error(`${err.page} was created, but its title was not written.`)
      selectPage(err.page)
    }
  }, [rootHandle.value, mdEntries, saveHold, selectPage])

  const title = doc?.name || 'Documentation'

  // Gate the viewer on the doc source: while the link resolves, or until the
  // first directory listing arrives, show one status under the bar instead of
  // flashing partial UI. A failed listing is a notice over the page, which
  // is read on its own.
  const status: ViewerStatusProps | null =
    resourceStatus('the documentation', linkedSource) ??
    (sourceKey && entries.loading && !entries.value
      ? { state: 'waiting', what: 'the documentation' }
      : null)
  if (status) return <DocPlaceholder title={title} status={status} />

  if (!sourceKey) {
    return (
      <DocPlaceholder
        title={title}
        status={{
          state: 'empty',
          message: 'This documentation has no source linked yet.',
        }}
      />
    )
  }

  const sidebarBody = (
    <DocSidebarBody
      searchQuery={searchQuery}
      onSearchChange={setSearchQuery}
      mdEntries={mdEntries}
      selectedPage={page.selectedPage}
      onSelectPage={handleSelectPage}
      onCreatePage={() => void handleCreatePage()}
    />
  )

  return (
    <div
      ref={setPortalContainer}
      className="bg-background-primary @container relative flex h-full w-full flex-col overflow-hidden"
    >
      <DocNavDrawer
        title={title}
        open={navOpen}
        onOpenChange={setNavOpen}
        portalContainer={portalContainer}
      >
        {sidebarBody}
      </DocNavDrawer>

      <div className="flex min-h-0 flex-1 overflow-hidden">
        {/* Sidebar: wide widths only */}
        <div className="border-border hidden w-55 shrink-0 flex-col border-r @lg:flex">
          {/* Header */}
          <div className="border-foreground/8 flex h-9 shrink-0 items-center gap-2 border-b px-3">
            <LuBookOpen className="text-foreground size-4 shrink-0" />
            <span className="text-foreground truncate text-sm font-semibold tracking-tight">
              {title}
            </span>
          </div>
          {sidebarBody}
        </div>

        {/* Content area */}
        <div className="flex min-w-0 flex-1 flex-col">
          {entries.error ? (
            <ViewerStatus
              state="failed"
              message={`Could not list the pages: ${entries.error.message}`}
              retry={entries.retry}
            />
          ) : null}
          <DocContent
            selectedPage={page.selectedPage}
            editing={page.editing}
            editContent={page.editContent}
            onEditContentChange={page.setEditContent}
            textResource={page.textResource}
            onToggleEdit={() => void page.toggleEdit()}
            onCancelEdit={page.cancelEdit}
          />
        </div>
      </div>
    </div>
  )
}
