/* eslint-disable react-doctor/no-giant-component */
import { type ReactNode, useCallback, useMemo, useState } from 'react'
import {
  LuLayoutDashboard,
  LuActivity,
  LuBriefcase,
  LuCpu,
  LuListTodo,
  LuPlay,
  LuServer,
  LuSquare,
  LuBox,
} from 'react-icons/lu'

import { resourceContent } from '@aptre/bldr-sdk/hooks/index.js'
import { useResourceValue } from '@aptre/bldr-sdk/hooks/useResource.js'
import { useStreamingResource } from '@aptre/bldr-sdk/hooks/useStreamingResource.js'
import { ForgeDashboard } from '@s4wave/core/forge/dashboard/dashboard.pb.js'
import { ForgeJobCreateOp } from '@s4wave/core/forge/job/job.pb.js'
import { CreateWizardObjectOp } from '@s4wave/sdk/world/wizard/wizard.pb.js'
import { buildWizardObjectKey } from '@s4wave/app/space/create-op-builders.js'
import type { ProcessBindingInfo } from '@s4wave/sdk/space/space.pb.js'
import { SpaceContentsContext } from '@s4wave/web/contexts/resource-contexts.js'

import type { ObjectViewerComponentProps } from '@s4wave/web/object/object.js'
import { getObjectKey } from '@s4wave/web/object/object.js'
import type { ForgeLinkedEntity } from '@s4wave/web/forge/useForgeLinkedEntities.js'
import { ViewerNotice } from '@s4wave/web/object/ViewerNotice.js'
import type { ViewerBarAction } from '@s4wave/web/object/ViewerBar.js'
import { useObjectName } from '@s4wave/web/object/object-viewer-context.js'
import { useForgeBlockData } from '@s4wave/web/forge/useForgeBlockData.js'
import {
  ForgeViewerShell,
  type ForgeViewerTab,
} from '@s4wave/web/forge/ForgeViewerShell.js'
import { StateBadge } from '@s4wave/web/forge/StateBadge.js'
import { SpaceContainerContext } from '@s4wave/web/contexts/space-container-context.js'
import { FactRow } from '@s4wave/web/ui/FactList.js'
import { LoadingInline } from '@s4wave/web/ui/loading/LoadingInline.js'
import { toast } from '@s4wave/web/ui/toast.js'
import {
  ForgeList,
  ForgeQuiet,
  ForgeRow,
  ForgeTime,
  RowPress,
} from './ForgeRow.js'
import { forgeKeyName, useForgeOpen } from './forge-format.js'
import {
  useForgeDashboardWork,
  type ForgeDashboardActivityEntry,
} from './useForgeDashboardActivity.js'
import { useVisibleObjectWizardTypeSet } from '../space/useVisibleObjectWizardTypeSet.js'
import { CreateWizardObjectOpTypeID } from '@s4wave/sdk/world/wizard/wizard_typeid.pb.js'
import { ForgeDashboardTypeID } from '../../core/forge/dashboard/dashboard_typeid.pb.js'
import { ForgeJobWizardTypeID } from '../wizard/wizard-types.js'

// entityKinds names and marks each Forge object kind once.
const entityKinds: Record<
  string,
  { one: string; many: string; icon: ReactNode }
> = {
  'forge/job': { one: 'Job', many: 'Jobs', icon: <LuBriefcase /> },
  'forge/cluster': { one: 'Cluster', many: 'Clusters', icon: <LuServer /> },
  'forge/worker': { one: 'Worker', many: 'Workers', icon: <LuCpu /> },
  'forge/task': { one: 'Task', many: 'Tasks', icon: <LuListTodo /> },
  'forge/pass': { one: 'Pass', many: 'Passes', icon: <LuPlay /> },
  'forge/execution': {
    one: 'Execution',
    many: 'Executions',
    icon: <LuActivity />,
  },
}

// count words a count with its singular or plural noun.
function count(n: number, one: string, many: string): string {
  return `${n} ${n === 1 ? one : many}`
}

// useDashboardBindings reads which Workers may run on this device, and
// the presses that start or stop them here. pending are the linked Workers
// still stopped here.
function useDashboardBindings(entities: ForgeLinkedEntity[]) {
  const contentsResource = SpaceContentsContext.useContext()
  const contents = useResourceValue(contentsResource)
  const contentsState = useStreamingResource(
    contentsResource,
    useCallback((contents, signal) => contents.watchState({}, signal), []),
    [],
  )
  const bindings: ProcessBindingInfo[] = useMemo(
    () => contentsState.value?.processBindings ?? [],
    [contentsState.value?.processBindings],
  )
  const pending = useMemo(() => {
    const approved = new Set(
      bindings.filter((b) => b.approved).map((b) => b.objectKey ?? ''),
    )
    return entities.filter(
      (e) => e.typeId === 'forge/worker' && !approved.has(e.objectKey),
    )
  }, [bindings, entities])
  const toggle = useCallback(
    async (bindingObjectKey: string, approved: boolean) => {
      if (!contents) return
      const binding = bindings.find((b) => b.objectKey === bindingObjectKey)
      await contents.setProcessBinding(
        bindingObjectKey,
        binding?.typeId ?? '',
        approved,
      )
    },
    [contents, bindings],
  )
  const startPending = useCallback(async () => {
    if (!contents || pending.length === 0) return
    await Promise.all(
      pending.map((worker) =>
        contents.setProcessBinding(worker.objectKey, worker.typeId ?? '', true),
      ),
    )
  }, [contents, pending])
  return {
    bindings,
    loading: contentsState.loading && bindings.length === 0,
    error: contentsState.error,
    retry: contentsState.retry,
    pending,
    toggle,
    startPending,
  }
}

// useDashboardCreation is the bar's Create Job and Create Cluster presses.
// opening names the wizard being opened, and error is the last failure to
// open one.
function useDashboardCreation(entities: ForgeLinkedEntity[]) {
  const { navigateToObjects, spaceWorld } = SpaceContainerContext.useContext()
  const visibleWizardTypeSet = useVisibleObjectWizardTypeSet()
  const [opening, setOpening] = useState<'cluster' | 'job' | null>(null)
  const [error, setError] = useState('')
  const canCreateCluster = visibleWizardTypeSet.has('forge/cluster')
  const canCreateJob = visibleWizardTypeSet.has('forge/job')

  // openWizard creates the wizard object for kind and opens it, saying so
  // while it opens and why if it fails.
  const openWizard = useCallback(
    async (
      kind: 'cluster' | 'job',
      wizardTypeId: string,
      targetTypeId: string,
      name: string,
      opts?: {
        initialStep?: number
        initialConfigData?: Uint8Array
      },
    ) => {
      setError('')
      setOpening(kind)
      try {
        const wizardKey = await buildWizardObjectKey(spaceWorld, name)
        const opData = CreateWizardObjectOp.toBinary({
          objectKey: wizardKey,
          wizardTypeId,
          targetTypeId,
          targetKeyPrefix: `${targetTypeId}/`,
          name,
          timestamp: new Date(),
          initialStep: opts?.initialStep,
          initialConfigData: opts?.initialConfigData,
        })
        await spaceWorld.applyWorldOp(CreateWizardObjectOpTypeID, opData, '')
        navigateToObjects([wizardKey])
      } catch {
        const message = `Could not open a new ${kind === 'job' ? 'Job' : 'Cluster'}. Try again.`
        setError(message)
        toast.error(message)
      } finally {
        setOpening(null)
      }
    },
    [navigateToObjects, spaceWorld],
  )

  // A new Job starts in the only Cluster when there is exactly one.
  const onlyCluster = useMemo(() => {
    const clusters = entities.filter((e) => e.typeId === 'forge/cluster')
    return clusters.length === 1 ? clusters[0].objectKey : ''
  }, [entities])

  const actions = useMemo(() => {
    const out: ViewerBarAction[] = []
    if (canCreateJob) {
      out.push({
        id: 'job',
        label: opening === 'job' ? 'Opening Job' : 'Create Job',
        icon: <LuBriefcase className="size-3.5" />,
        variant: 'primary',
        disabled: opening !== null,
        onClick: () => {
          void openWizard('job', ForgeJobWizardTypeID, 'forge/job', 'Job', {
            initialStep: onlyCluster ? 1 : 0,
            initialConfigData: ForgeJobCreateOp.toBinary({
              jobKey: '',
              clusterKey: onlyCluster,
              taskDefs: [],
              timestamp: new Date(),
            }),
          })
        },
      })
    }
    if (canCreateCluster) {
      out.push({
        id: 'cluster',
        label: opening === 'cluster' ? 'Opening Cluster' : 'Create Cluster',
        icon: <LuServer className="size-3.5" />,
        disabled: opening !== null,
        fold: 'md',
        onClick: () => {
          void openWizard(
            'cluster',
            'wizard/forge/cluster',
            'forge/cluster',
            'cluster',
          )
        },
      })
    }
    return out
  }, [canCreateCluster, canCreateJob, onlyCluster, opening, openWizard])

  return { actions, opening, error }
}

// ActivityView lists what happened lately, newest first, with work still
// running marked.
function ActivityView({
  entries,
  loading,
  linked,
}: {
  entries: ForgeDashboardActivityEntry[]
  loading: boolean
  linked: number
}) {
  const open = useForgeOpen()
  if (entries.length === 0) {
    return (
      <ForgeQuiet icon={<LuActivity />}>
        {loading ? (
          <LoadingInline
            label="Loading recent activity"
            size="sm"
            tone="subtle"
          />
        ) : linked === 0 ? (
          'No Forge work yet. Create a Job to describe work to run, or a Cluster to group the Workers that run it.'
        ) : (
          'Nothing has happened yet. Changes to Jobs, Tasks and runs show here.'
        )}
      </ForgeQuiet>
    )
  }
  return (
    <ForgeList label="Recent activity">
      {entries.map((entry) => {
        const key = entry.objectKey
        const kind = entityKinds[entry.typeId ?? '']
        const detail =
          key && entry.detail === key
            ? forgeKeyName(key, kind?.one ?? 'Object')
            : entry.detail
        return (
          <ForgeRow
            key={entry.id}
            icon={kind?.icon ?? <LuActivity />}
            name={entry.title}
            secondary={detail}
            meta={<ForgeTime date={entry.timestamp} />}
            badge={
              entry.active ? (
                <StateBadge state={0} labels={{ 0: 'Running' }} />
              ) : null
            }
            onOpen={key && open ? () => open(key) : undefined}
            openLabel={key ? `Open ${detail}` : undefined}
          />
        )
      })}
    </ForgeList>
  )
}

// LinkedWorkView lists the Forge objects the dashboard links, by kind.
function LinkedWorkView({
  entities,
  loading,
}: {
  entities: ForgeLinkedEntity[]
  loading: boolean
}) {
  const open = useForgeOpen()
  if (entities.length === 0) {
    return (
      <ForgeQuiet icon={<LuBox />}>
        {loading ? (
          <LoadingInline label="Loading linked work" size="sm" tone="subtle" />
        ) : (
          'Nothing linked yet. Create a Job or a Cluster to see it here.'
        )}
      </ForgeQuiet>
    )
  }
  return (
    <ForgeList label="Linked work">
      {entities.map((entity) => {
        const kind = entityKinds[entity.typeId]
        const name = forgeKeyName(entity.objectKey, kind?.one ?? 'Object')
        return (
          <ForgeRow
            key={entity.objectKey}
            icon={kind?.icon ?? <LuBox />}
            name={name}
            secondary={entity.objectKey}
            meta={kind?.one ?? entity.typeId}
            onOpen={open ? () => open(entity.objectKey) : undefined}
            openLabel={`Open ${name}`}
          />
        )
      })}
    </ForgeList>
  )
}

// ApprovalsView lists each Worker's approval on this device, with the
// press that starts or stops it here.
function ApprovalsView({
  bindings,
}: {
  bindings: ReturnType<typeof useDashboardBindings>
}) {
  const open = useForgeOpen()
  if (bindings.error) {
    return (
      <ViewerNotice
        tone="alert"
        role="alert"
        actions={<RowPress label="Retry" onClick={bindings.retry} />}
      >
        Forge could not read which Workers may run here.
      </ViewerNotice>
    )
  }
  if (bindings.bindings.length === 0) {
    return (
      <ForgeQuiet icon={<LuCpu />}>
        {bindings.loading ? (
          <LoadingInline label="Loading approvals" size="sm" tone="subtle" />
        ) : (
          'No Workers to approve. Workers show here once they are linked.'
        )}
      </ForgeQuiet>
    )
  }
  return (
    <ForgeList label="Approvals">
      {bindings.bindings.map((binding) => {
        const key = binding.objectKey ?? ''
        const approved = binding.approved ?? false
        const name = forgeKeyName(key, 'Worker')
        return (
          <ForgeRow
            key={key}
            icon={<LuCpu />}
            name={name}
            secondary={key}
            badge={
              <StateBadge
                state={0}
                labels={{ 0: approved ? 'Started' : 'Stopped' }}
              />
            }
            trailing={
              <RowPress
                label={approved ? 'Stop' : 'Start'}
                icon={approved ? <LuSquare /> : <LuPlay />}
                onClick={() => void bindings.toggle(key, !approved)}
              />
            }
            onOpen={open ? () => open(key) : undefined}
            openLabel={`Open ${name}`}
          />
        )
      })}
    </ForgeList>
  )
}

// DashboardCounts are the dashboard's linked work by kind.
interface DashboardCounts {
  jobs: number
  clusters: number
  workers: number
  active: number
}

// dashboardDescription words the dashboard's work for the bar.
function dashboardDescription(counts: DashboardCounts, linked: number): string {
  if (linked === 0) return 'No Forge work yet'
  const parts = [count(counts.jobs, 'Job', 'Jobs')]
  if (counts.active) parts.push(`${counts.active} in progress`)
  return parts.join(', ')
}

// DashboardFacts count the linked work by kind and what is in progress.
function DashboardFacts({
  counts,
  objectKey,
}: {
  counts: DashboardCounts
  objectKey: string
}) {
  return (
    <>
      {(
        [
          ['Jobs', counts.jobs],
          ['Clusters', counts.clusters],
          ['Workers', counts.workers],
          ['In progress', counts.active],
        ] as const
      ).map(([label, n]) => (
        <FactRow
          key={label}
          kind="text"
          label={label}
          value={String(n)}
          control={null}
        />
      ))}
      <FactRow label="Object key" value={objectKey} />
    </>
  )
}

// DashboardNotices say what is opening, what failed and which Workers are
// stopped on this device, each with its recovery press.
function DashboardNotices({
  opening,
  creationError,
  keptError,
  retryKept,
  pending,
  startPending,
}: {
  opening: 'cluster' | 'job' | null
  creationError: string
  keptError: Error | null
  retryKept: () => void
  pending: number
  startPending: () => Promise<void>
}) {
  return (
    <>
      {opening && (
        <ViewerNotice
          testId="forge-dashboard-opening"
          role="status"
          tone="brand"
        >
          {opening === 'job' ? 'Opening a new Job' : 'Opening a new Cluster'}
        </ViewerNotice>
      )}
      {creationError && (
        <ViewerNotice
          testId="forge-dashboard-creation-error"
          role="alert"
          tone="alert"
        >
          {creationError}
        </ViewerNotice>
      )}
      {keptError && (
        <ViewerNotice
          testId="forge-dashboard-kept-failure"
          role="alert"
          tone="alert"
          actions={<RowPress label="Retry" onClick={retryKept} />}
        >
          Could not refresh this dashboard, so the work below may be out of
          date: {keptError.message}
        </ViewerNotice>
      )}
      {pending > 0 && (
        <ViewerNotice
          testId="forge-dashboard-pending-workers"
          role="status"
          tone="warning"
          actions={
            <RowPress
              label={pending === 1 ? 'Start' : 'Start all'}
              icon={<LuPlay />}
              onClick={() => void startPending()}
            />
          }
        >
          {pending === 1
            ? 'A Worker in this Space is stopped on this device, so its tasks wait.'
            : `${pending} Workers in this Space are stopped on this device, so their tasks wait.`}
        </ViewerNotice>
      )}
    </>
  )
}

/**
 * ForgeDashboardViewer is a Space's Forge control panel: what happened
 * lately first, then the Jobs, Clusters and Workers it links, and which
 * Workers may run on this device. The counts sit in the facts column, and
 * a Worker waiting to start is a notice with its Start press.
 */
export function ForgeDashboardViewer({
  objectInfo,
  worldState,
  objectState,
}: ObjectViewerComponentProps) {
  const objectKey = getObjectKey(objectInfo)
  const dashboard = useForgeBlockData(
    objectState,
    ForgeDashboardTypeID,
    ForgeDashboard,
  )
  useObjectName(dashboard?.name)

  const { members, entities, entries } = useForgeDashboardWork(
    worldState,
    objectKey,
    dashboard,
  )
  // Until the first read of the linked work succeeds, a read failure is the
  // dashboard's failure. After that read, the rows stay and the watch reopens.
  const loading = !resourceContent(members)
  const worldError = worldState.error ?? (loading ? members.error : null)
  const retryWorld = worldState.error ? worldState.retry : members.retry
  const keptError = loading ? null : members.error

  const counts = useMemo<DashboardCounts>(() => {
    const kinds: Record<string, number> = {}
    for (const e of entities) kinds[e.typeId] = (kinds[e.typeId] ?? 0) + 1
    return {
      jobs: kinds['forge/job'] ?? 0,
      clusters: kinds['forge/cluster'] ?? 0,
      workers: kinds['forge/worker'] ?? 0,
      active: entries.filter((entry) => entry.active).length,
    }
  }, [entities, entries])

  const bindings = useDashboardBindings(entities)
  const creation = useDashboardCreation(entities)

  const tabs: ForgeViewerTab[] = [
    {
      id: 'activity',
      label: 'Activity',
      content: (
        <ActivityView
          entries={entries}
          loading={loading}
          linked={entities.length}
        />
      ),
    },
    {
      id: 'work',
      label: 'Linked work',
      content: <LinkedWorkView entities={entities} loading={loading} />,
    },
    {
      id: 'bindings',
      label: 'Approvals',
      content: <ApprovalsView bindings={bindings} />,
    },
  ]

  return (
    <ForgeViewerShell
      icon={<LuLayoutDashboard className="size-4" />}
      title={dashboard?.name || 'Forge Dashboard'}
      description={
        loading ? undefined : dashboardDescription(counts, entities.length)
      }
      tabs={tabs}
      headerActions={creation.actions}
      notices={
        <DashboardNotices
          opening={creation.opening}
          creationError={creation.error}
          keptError={keptError}
          retryKept={members.retry}
          pending={bindings.pending.length}
          startPending={bindings.startPending}
        />
      }
      side={{
        label: 'Forge',
        facts: <DashboardFacts counts={counts} objectKey={objectKey} />,
      }}
      status={
        worldError
          ? {
              state: 'failed',
              message:
                'Could not read the Forge work linked to this dashboard. Try again to reload it.',
              retry: retryWorld,
            }
          : null
      }
      stateKey={objectKey}
    />
  )
}
