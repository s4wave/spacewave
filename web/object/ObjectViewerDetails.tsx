import { useCallback, useState, type ReactNode } from 'react'
import type { Resource } from '@aptre/bldr-sdk/hooks/useResource.js'
import type { IWorldState } from '@s4wave/sdk/world/world-state.js'
import {
  LuDownload,
  LuEye,
  LuHardDrive,
  LuHistory,
  LuInfo,
  LuNetwork,
  LuTrash2,
  LuTriangleAlert,
} from 'react-icons/lu'
import { RxCube } from 'react-icons/rx'

import {
  BreadcrumbInspectorShell,
  type BreadcrumbInspectorShellProps,
} from '@s4wave/web/frame/BreadcrumbInspectorShell.js'
import { DashboardButton } from '@s4wave/web/ui/DashboardButton.js'
import { FactList, FactRow } from '@s4wave/web/ui/FactList.js'
import {
  SettingsCard,
  SettingsSection,
} from '@s4wave/web/ui/SettingsSection.js'
import { downloadURL } from '@s4wave/web/download.js'
import { cn } from '@s4wave/web/style/utils.js'
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from '@s4wave/web/ui/dialog.js'
import {
  Tabs,
  TabsContent,
  TabsList,
  TabsTrigger,
} from '@s4wave/web/ui/tabs.js'
import { useOnlineStatus } from '@s4wave/web/hooks/useOnlineStatus.js'

import type { ObjectViewerComponent } from './object.js'
import { ObjectRelationsSection } from './relations/ObjectRelations.js'
import { ObjectHistoryLens } from './inspector/ObjectHistoryLens.js'
import { ObjectStorageLens } from './inspector/ObjectStorageLens.js'

// ObjectLens is one of the Inspector's views of the object.
export type ObjectLens = 'overview' | 'relations' | 'history' | 'storage'

// lensTabs lists the lenses that read the World, in tab order.
const lensTabs: {
  lens: Exclude<ObjectLens, 'overview'>
  label: string
  icon: ReactNode
}[] = [
  {
    lens: 'relations',
    label: 'Relations',
    icon: <LuNetwork aria-hidden className="size-3.5" />,
  },
  {
    lens: 'history',
    label: 'History',
    icon: <LuHistory aria-hidden className="size-3.5" />,
  },
  {
    lens: 'storage',
    label: 'Storage',
    icon: <LuHardDrive aria-hidden className="size-3.5" />,
  },
]

// overviewTab is the Overview lens, which reads nothing.
const overviewTab = {
  lens: 'overview' as const,
  label: 'Overview',
  icon: <LuInfo aria-hidden className="size-3.5" />,
}

// ObjectViewerDetailsProps are the props of ObjectViewerDetails.
export interface ObjectViewerDetailsProps {
  objectKey: string
  typeID: string
  rootRef?: string
  exportUrl?: string
  availableComponents: ObjectViewerComponent[]
  selectedComponent?: ObjectViewerComponent
  missingComponentID?: string
  onComponentSelect: (component: ObjectViewerComponent) => void
  onCloseClick?: () => void
  onDeleteConfirm?: () => Promise<void>
  // world is the World holding the object; with it the details offer the
  // Relations, History and Storage lenses.
  world?: Resource<IWorldState>
  // onOpenObject opens a related object. The details close after it.
  onOpenObject?: (objectKey: string) => void
  // canWrite is set when the person may write the Space, which offers link
  // editing in the Relations lens while online.
  canWrite?: boolean
}

// ObjectViewerDetails is the Object Inspector: an Overview of the object's
// metadata, viewer selection and actions, and, given its World, the
// Relations, History and Storage lenses. A lens reads only once selected and
// keeps what it read until the details close.
export function ObjectViewerDetails({
  objectKey,
  typeID,
  rootRef,
  exportUrl,
  availableComponents,
  selectedComponent,
  missingComponentID,
  onComponentSelect,
  onCloseClick,
  onDeleteConfirm,
  world,
  onOpenObject,
  canWrite,
}: ObjectViewerDetailsProps) {
  const online = useOnlineStatus()
  const offline = !online || !!world?.error

  const overview = (
    <ObjectOverview
      objectKey={objectKey}
      typeID={typeID}
      rootRef={rootRef}
      exportUrl={exportUrl}
      availableComponents={availableComponents}
      selectedComponent={selectedComponent}
      missingComponentID={missingComponentID}
      onComponentSelect={onComponentSelect}
      onCloseClick={onCloseClick}
      onDeleteConfirm={offline ? undefined : onDeleteConfirm}
    />
  )

  const shell: ObjectShellProps = {
    icon: <RxCube />,
    title: objectKey,
    scope: 'Object',
    onClose: onCloseClick,
  }
  if (!world) {
    return (
      <BreadcrumbInspectorShell {...shell}>{overview}</BreadcrumbInspectorShell>
    )
  }
  return (
    <ObjectLensTabs
      shell={shell}
      world={world}
      objectKey={objectKey}
      offline={offline}
      canWrite={canWrite}
      overview={overview}
      onOpenObject={onOpenObject}
      onCloseClick={onCloseClick}
    />
  )
}

// ObjectShellProps are the shell props the Inspector draws its lenses in.
type ObjectShellProps = Omit<BreadcrumbInspectorShellProps, 'children' | 'tabs'>

// ObjectLensTabs switches between the Overview and the lenses that read the
// World, with the lens tabs in the shell's top bar. A lens mounts, and so
// reads, when first selected, and stays mounted until the details close.
function ObjectLensTabs({
  shell,
  world,
  objectKey,
  offline,
  canWrite,
  overview,
  onOpenObject,
  onCloseClick,
}: {
  shell: ObjectShellProps
  world: Resource<IWorldState>
  objectKey: string
  offline: boolean
  canWrite?: boolean
  overview: ReactNode
  onOpenObject?: (objectKey: string) => void
  onCloseClick?: () => void
}) {
  const [lens, setLens] = useState<ObjectLens>('overview')
  const [visited, setVisited] = useState<ReadonlySet<ObjectLens>>(
    () => new Set(['overview']),
  )

  // Selecting a lens mounts it, and it stays mounted once visited.
  const handleLensChange = useCallback((next: string) => {
    const nextLens = next as ObjectLens
    setLens(nextLens)
    setVisited((prev) =>
      prev.has(nextLens) ? prev : new Set([...prev, nextLens]),
    )
  }, [])

  // Opening a related object leaves these details for its viewer.
  const handleOpenRelated = useCallback(
    (relatedKey: string) => {
      onOpenObject?.(relatedKey)
      onCloseClick?.()
    },
    [onOpenObject, onCloseClick],
  )

  const lenses: Record<Exclude<ObjectLens, 'overview'>, ReactNode> = {
    relations: (
      <ObjectRelationsSection
        world={world}
        objectKey={objectKey}
        offline={offline}
        canWrite={canWrite}
        onOpenObject={onOpenObject ? handleOpenRelated : undefined}
      />
    ),
    history: (
      <ObjectHistoryLens
        world={world}
        objectKey={objectKey}
        offline={offline}
      />
    ),
    storage: (
      <ObjectStorageLens
        world={world}
        objectKey={objectKey}
        offline={offline}
      />
    ),
  }

  const tabs = (
    <TabsList variant="bar" aria-label="Inspector lenses">
      {[overviewTab, ...lensTabs].map((tab) => (
        <TabsTrigger
          key={tab.lens}
          value={tab.lens}
          aria-label={tab.label}
          title={tab.label}
          variant="bar"
        >
          {tab.icon}
          <span className="hidden @lg:inline">{tab.label}</span>
        </TabsTrigger>
      ))}
    </TabsList>
  )

  return (
    <Tabs
      value={lens}
      onValueChange={handleLensChange}
      variant="bar"
      className="h-full w-full"
    >
      <BreadcrumbInspectorShell {...shell} tabs={tabs}>
        <TabsContent value="overview">{overview}</TabsContent>
        {lensTabs.map((tab) =>
          visited.has(tab.lens) ? (
            <TabsContent
              key={tab.lens}
              value={tab.lens}
              forceMount
              className="data-[state=inactive]:hidden"
            >
              {lenses[tab.lens]}
            </TabsContent>
          ) : null,
        )}
      </BreadcrumbInspectorShell>
    </Tabs>
  )
}

// ObjectOverviewProps are the props of ObjectOverview.
type ObjectOverviewProps = Omit<
  ObjectViewerDetailsProps,
  'world' | 'onOpenObject' | 'canWrite'
>

// ObjectOverview shows what the viewer already holds, as the settings pages
// do: titled sections over hairline-divided cards. Details lists the object's
// key, type and root; Viewer picks the viewer that draws it; Data exports it
// and, when allowed, deletes it.
function ObjectOverview({
  objectKey,
  typeID,
  rootRef,
  exportUrl,
  availableComponents,
  selectedComponent,
  missingComponentID,
  onComponentSelect,
  onCloseClick,
  onDeleteConfirm,
}: ObjectOverviewProps) {
  return (
    <div className="space-y-6">
      <SettingsSection title="Details">
        <SettingsCard>
          <div className="px-3.5 py-1.5">
            <FactList>
              <FactRow label="Key" value={objectKey} />
              <FactRow label="Type" value={typeID} />
              {rootRef && <FactRow label="Root ref" value={rootRef} />}
            </FactList>
          </div>
        </SettingsCard>
      </SettingsSection>

      {availableComponents.length > 0 && (
        <ViewerSection
          availableComponents={availableComponents}
          selectedComponent={selectedComponent}
          missingComponentID={missingComponentID}
          onComponentSelect={onComponentSelect}
          onOpenViewer={onCloseClick}
        />
      )}

      {(exportUrl || onDeleteConfirm) && (
        <SettingsSection title="Data">
          <SettingsCard>
            {exportUrl && <ExportRow exportUrl={exportUrl} />}
            {onDeleteConfirm && (
              <DeleteRow
                objectKey={objectKey}
                onDeleteConfirm={onDeleteConfirm}
              />
            )}
          </SettingsCard>
        </SettingsSection>
      )}
    </div>
  )
}

// ViewerSection lists the viewers that can draw the object as one radio
// group. A press selects the viewer at once and the selection shows before
// the parent's selection arrives back; Open viewer closes the details onto it.
function ViewerSection({
  availableComponents,
  selectedComponent,
  missingComponentID,
  onComponentSelect,
  onOpenViewer,
}: {
  availableComponents: ObjectViewerComponent[]
  selectedComponent?: ObjectViewerComponent
  missingComponentID?: string
  onComponentSelect: (component: ObjectViewerComponent) => void
  onOpenViewer?: () => void
}) {
  const [selectedOverride, setSelectedOverride] = useState<string>()
  const selectedID = selectedOverride ?? selectedComponent?.componentID

  const handleSelect = useCallback(
    (component: ObjectViewerComponent) => {
      setSelectedOverride(component.componentID)
      onComponentSelect(component)
    },
    [onComponentSelect],
  )

  return (
    <SettingsSection
      title="Viewer"
      action={
        onOpenViewer && selectedID ? (
          <DashboardButton
            variant="primary"
            icon={<LuEye aria-hidden className="size-3.5" />}
            onClick={onOpenViewer}
          >
            Open viewer
          </DashboardButton>
        ) : undefined
      }
    >
      <SettingsCard className="overflow-hidden">
        {missingComponentID && (
          <div className="flex items-start gap-3 px-3.5 py-2.5 text-xs">
            <span aria-hidden className="flex h-5 w-4 shrink-0 items-center">
              <LuTriangleAlert className="text-warning size-3.5" />
            </span>
            <p className="text-foreground-alt min-w-0 leading-relaxed">
              The viewer this object asked for is not installed:{' '}
              <span
                className="text-foreground font-mono break-all"
                title={missingComponentID}
              >
                {missingComponentID}
              </span>
            </p>
          </div>
        )}
        <div
          role="radiogroup"
          aria-label="Viewer"
          className="divide-foreground/6 divide-y"
        >
          {availableComponents.map((component) => (
            <ViewerOption
              key={component.componentID}
              component={component}
              selected={selectedID === component.componentID}
              onSelect={handleSelect}
            />
          ))}
        </div>
      </SettingsCard>
    </SettingsSection>
  )
}

// ViewerOption is one viewer row: a radio dot, the viewer's name and its
// component ID on a muted line that truncates.
function ViewerOption({
  component,
  selected,
  onSelect,
}: {
  component: ObjectViewerComponent
  selected: boolean
  onSelect: (component: ObjectViewerComponent) => void
}) {
  return (
    <button
      type="button"
      role="radio"
      aria-checked={selected}
      onClick={() => onSelect(component)}
      className={cn(
        'flex w-full cursor-pointer items-center gap-3 px-3.5 py-2.5 text-left transition-colors duration-150 outline-none',
        'focus-visible:ring-brand/50 focus-visible:ring-1 focus-visible:ring-inset',
        selected ? 'bg-brand/5' : 'hover:bg-foreground/3',
      )}
    >
      <span
        aria-hidden
        className={cn(
          'flex size-4 shrink-0 items-center justify-center rounded-full border-2 transition-colors duration-150',
          selected ? 'border-brand' : 'border-foreground/30',
        )}
      >
        {selected && <span className="bg-brand size-2 rounded-full" />}
      </span>
      <span className="min-w-0 flex-1">
        <span className="text-foreground block truncate text-xs font-medium select-none">
          {component.name}
        </span>
        <span
          className="text-foreground-alt/60 block truncate font-mono text-xs select-none"
          title={component.componentID}
        >
          {component.componentID}
        </span>
      </span>
    </button>
  )
}

// DataRow is one row of the Data card: a title over a muted line, with its
// action on the right edge.
function DataRow({
  title,
  description,
  failed,
  action,
}: {
  title: string
  description: string
  failed?: boolean
  action: ReactNode
}) {
  return (
    <div className="flex items-center justify-between gap-3 px-3.5 py-3">
      <div className="min-w-0">
        <h3 className="text-foreground truncate text-xs font-medium select-none">
          {title}
        </h3>
        <p
          role={failed ? 'alert' : undefined}
          className={cn(
            'mt-0.5 truncate text-xs',
            failed ? 'text-destructive' : 'text-foreground-alt/60',
          )}
        >
          {description}
        </p>
      </div>
      <div className="flex w-24 shrink-0 justify-end">{action}</div>
    </div>
  )
}

// ExportStatus is the lifecycle of one export: a press prepares the archive,
// which starts the download or fails; either end allows another press.
type ExportStatus = 'idle' | 'busy' | 'success' | 'failure'

// exportCopy is what the export row says in each status.
const exportCopy: Record<ExportStatus, { line: string; press: string }> = {
  idle: { line: "Download this object's contents.", press: 'Export' },
  busy: { line: 'Preparing the archive…', press: 'Preparing…' },
  success: { line: 'Download started.', press: 'Export' },
  failure: { line: 'Export could not be prepared.', press: 'Try again' },
}

// ExportRow exports the object's contents as a zip archive.
function ExportRow({ exportUrl }: { exportUrl: string }) {
  const [status, setStatus] = useState<ExportStatus>('idle')

  const handleExport = useCallback(async () => {
    if (status === 'busy') return
    setStatus('busy')
    try {
      await downloadURL(exportUrl)
      setStatus('success')
    } catch (err: unknown) {
      console.error('failed to export object data', err)
      setStatus('failure')
    }
  }, [exportUrl, status])

  const copy = exportCopy[status]
  return (
    <DataRow
      title="Export as zip"
      description={copy.line}
      failed={status === 'failure'}
      action={
        <DashboardButton
          icon={<LuDownload aria-hidden className="size-3.5" />}
          onClick={() => void handleExport()}
          disabled={status === 'busy'}
          aria-busy={status === 'busy'}
          className="w-full justify-center"
        >
          {copy.press}
        </DashboardButton>
      }
    />
  )
}

// DeleteRow deletes the object after the person confirms in a dialog that
// names it. A failed delete keeps the dialog open with the reason.
function DeleteRow({
  objectKey,
  onDeleteConfirm,
}: {
  objectKey: string
  onDeleteConfirm: () => Promise<void>
}) {
  const [dialogOpen, setDialogOpen] = useState(false)
  const [submitting, setSubmitting] = useState(false)
  const [error, setError] = useState<string>()

  const handleDialogOpenChange = useCallback((next: boolean) => {
    if (!next) {
      setError(undefined)
      setSubmitting(false)
    }
    setDialogOpen(next)
  }, [])

  const handleDelete = useCallback(async () => {
    setSubmitting(true)
    setError(undefined)
    try {
      await onDeleteConfirm()
      handleDialogOpenChange(false)
    } catch (err) {
      console.error('failed to delete object', err)
      setError('Delete could not be completed. Try again.')
      setSubmitting(false)
    }
  }, [handleDialogOpenChange, onDeleteConfirm])

  return (
    <>
      <DataRow
        title="Delete object"
        description="This cannot be undone."
        action={
          <DashboardButton
            variant="destructive"
            icon={<LuTrash2 aria-hidden className="size-3.5" />}
            onClick={() => setDialogOpen(true)}
            className="w-full justify-center"
          >
            Delete…
          </DashboardButton>
        }
      />

      <Dialog open={dialogOpen} onOpenChange={handleDialogOpenChange}>
        <DialogContent>
          <DialogHeader>
            <DialogTitle>Delete object</DialogTitle>
            <DialogDescription>
              This will permanently delete &ldquo;{objectKey}&rdquo; and all its
              data.
            </DialogDescription>
          </DialogHeader>

          {error && (
            <p role="alert" className="text-destructive text-xs">
              {error}
            </p>
          )}

          <DialogFooter>
            <DashboardButton
              icon={null}
              onClick={() => handleDialogOpenChange(false)}
              disabled={submitting}
              className="justify-center"
            >
              Cancel
            </DashboardButton>
            <DashboardButton
              variant="destructive"
              icon={<LuTrash2 aria-hidden className="size-3.5" />}
              onClick={() => void handleDelete()}
              disabled={submitting}
              aria-busy={submitting}
              className="justify-center"
            >
              {submitting ? 'Deleting…' : 'Delete object'}
            </DashboardButton>
          </DialogFooter>
        </DialogContent>
      </Dialog>
    </>
  )
}
