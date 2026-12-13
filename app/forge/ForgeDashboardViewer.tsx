/* eslint-disable react-doctor/no-giant-component */
import { useCallback, useMemo, useState } from 'react'
import {
  LuLayoutDashboard,
  LuBox,
  LuActivity,
  LuBriefcase,
  LuPlus,
  LuServer,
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
import { ViewerNotice } from '@s4wave/web/object/ViewerNotice.js'
import type { ViewerBarAction } from '@s4wave/web/object/ViewerBar.js'
import { useObjectName } from '@s4wave/web/object/object-viewer-context.js'
import { useForgeBlockData } from '@s4wave/web/forge/useForgeBlockData.js'
import {
  ForgeViewerShell,
  type ForgeViewerTab,
} from '@s4wave/web/forge/ForgeViewerShell.js'
import { ForgeEntityLink } from '@s4wave/web/forge/ForgeEntityLink.js'
import { StateBadge } from '@s4wave/web/forge/StateBadge.js'
import { SpaceContainerContext } from '@s4wave/web/contexts/space-container-context.js'
import { Button } from '@s4wave/web/ui/button.js'
import { InfoCard } from '@s4wave/web/ui/InfoCard.js'
import { LoadingCard } from '@s4wave/web/ui/loading/LoadingCard.js'
import { toast } from '@s4wave/web/ui/toast.js'
import { ProcessBindingList } from './ProcessBindingList.js'
import { useForgeDashboardWork } from './useForgeDashboardActivity.js'
import { useVisibleObjectWizardTypeSet } from '../space/useVisibleObjectWizardTypeSet.js'
import { CreateWizardObjectOpTypeID } from '@s4wave/sdk/world/wizard/wizard_typeid.pb.js'
import { ForgeDashboardTypeID } from '../../core/forge/dashboard/dashboard_typeid.pb.js'
import { ForgeJobWizardTypeID } from '../wizard/wizard-types.js'

// entityTypeLabels names each Forge object kind once.
const entityTypeLabels: Record<string, string> = {
  'forge/task': 'Task',
  'forge/job': 'Job',
  'forge/cluster': 'Cluster',
  'forge/worker': 'Worker',
  'forge/pass': 'Pass',
  'forge/execution': 'Execution',
}

// entityTypePlurals names each Forge object kind in a count.
const entityTypePlurals: Record<string, string> = {
  'forge/task': 'Tasks',
  'forge/job': 'Jobs',
  'forge/cluster': 'Clusters',
  'forge/worker': 'Workers',
  'forge/pass': 'Passes',
  'forge/execution': 'Executions',
}

// ActivityTime is an activity entry's local time, its exact ISO time on hover.
function ActivityTime({ at }: { at: Date }) {
  const iso = at.toISOString()
  return (
    <time dateTime={iso} title={iso}>
      {at.toLocaleString()}
    </time>
  )
}

// ForgeDashboardViewer displays a Forge Dashboard unified control panel.
// It uses client-side data access: useForgeBlockData for the dashboard block,
// lookupGraphQuads for linked entities, SpaceContents for process bindings.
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
  const { navigateToObjects, spaceWorld } = SpaceContainerContext.useContext()
  const visibleWizardTypeSet = useVisibleObjectWizardTypeSet()

  const {
    members,
    entities,
    entries: activityEntries,
  } = useForgeDashboardWork(worldState, objectKey, dashboard)
  // Until the first read of the linked work succeeds, a read failure is the
  // dashboard's failure. After that read, the rows stay and the watch reopens.
  const entitiesLoading = !resourceContent(members)
  const activityLoading = entitiesLoading
  const worldError =
    worldState.error ?? (entitiesLoading ? members.error : null)
  const retryWorld = worldState.error ? worldState.retry : members.retry
  // A failure after the first value keeps the rows and draws a notice with
  // Retry above them while the watch reopens.
  const membersError = members.error
  const membersRetry = members.retry
  const keptFailure = useMemo(
    () =>
      !entitiesLoading && membersError ? (
        <ViewerNotice
          testId="forge-dashboard-kept-failure"
          role="alert"
          tone="alert"
          actions={
            <Button variant="outline" size="xs" onClick={membersRetry}>
              Retry
            </Button>
          }
        >
          Could not refresh this dashboard, so the work below may be out of
          date: {membersError.message}
        </ViewerNotice>
      ) : null,
    [entitiesLoading, membersError, membersRetry],
  )

  // Group entities by type for summary cards.
  const typeCounts = useMemo(() => {
    const counts: Record<string, number> = {}
    for (const e of entities) {
      const label = entityTypePlurals[e.typeId] ?? e.typeId
      counts[label] = (counts[label] ?? 0) + 1
    }
    return counts
  }, [entities])
  const summaryMetrics = useMemo(() => {
    const activeWorkCount = activityEntries.filter(
      (entry) => entry.active ?? false,
    ).length

    return [
      {
        label: 'Jobs',
        count: entities.filter((entity) => entity.typeId === 'forge/job')
          .length,
      },
      {
        label: 'Workers',
        count: entities.filter((entity) => entity.typeId === 'forge/worker')
          .length,
      },
      {
        label: 'Clusters',
        count: entities.filter((entity) => entity.typeId === 'forge/cluster')
          .length,
      },
      { label: 'In progress', count: activeWorkCount },
    ]
  }, [activityEntries, entities])

  // Get process bindings from SpaceContents.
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
  const bindingsLoading = contentsState.loading && bindings.length === 0
  const bindingsError = contentsState.error
  const bindingsByObjectKey = useMemo(
    () =>
      new Map(bindings.map((binding) => [binding.objectKey ?? '', binding])),
    [bindings],
  )
  const pendingWorkers = useMemo(
    () =>
      entities.filter((entity) => {
        if (entity.typeId !== 'forge/worker') return false
        return !(bindingsByObjectKey.get(entity.objectKey)?.approved ?? false)
      }),
    [bindingsByObjectKey, entities],
  )
  const clusterEntities = useMemo(
    () => entities.filter((entity) => entity.typeId === 'forge/cluster'),
    [entities],
  )
  const [openingAction, setOpeningAction] = useState<'cluster' | 'job' | null>(
    null,
  )
  const [creationError, setCreationError] = useState('')
  const canCreateCluster = visibleWizardTypeSet.has('forge/cluster')
  const canCreateJob = visibleWizardTypeSet.has('forge/job')

  const openWizard = useCallback(
    async (
      wizardTypeId: string,
      targetTypeId: string,
      targetKeyPrefix: string,
      name: string,
      opts?: {
        initialStep?: number
        initialConfigData?: Uint8Array
      },
    ) => {
      const wizardKey = await buildWizardObjectKey(spaceWorld, name)
      const opData = CreateWizardObjectOp.toBinary({
        objectKey: wizardKey,
        wizardTypeId,
        targetTypeId,
        targetKeyPrefix,
        name,
        timestamp: new Date(),
        initialStep: opts?.initialStep,
        initialConfigData: opts?.initialConfigData,
      })
      await spaceWorld.applyWorldOp(CreateWizardObjectOpTypeID, opData, '')
      navigateToObjects([wizardKey])
    },
    [navigateToObjects, spaceWorld],
  )

  const handleToggle = useCallback(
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
  const handleStartWorkers = useCallback(async () => {
    if (!contents || pendingWorkers.length === 0) return
    await Promise.all(
      pendingWorkers.map((worker) =>
        contents.setProcessBinding(worker.objectKey, worker.typeId ?? '', true),
      ),
    )
  }, [contents, pendingWorkers])
  const handleCreateCluster = useCallback(async () => {
    setCreationError('')
    setOpeningAction('cluster')
    try {
      await openWizard(
        'wizard/forge/cluster',
        'forge/cluster',
        'forge/cluster/',
        'cluster',
      )
    } catch {
      const message = 'Could not open a new Cluster. Try again.'
      setCreationError(message)
      toast.error(message)
    } finally {
      setOpeningAction(null)
    }
  }, [openWizard])
  const handleCreateJob = useCallback(async () => {
    setCreationError('')
    setOpeningAction('job')
    try {
      const selectedClusterKey =
        clusterEntities.length === 1
          ? (clusterEntities[0]?.objectKey ?? '')
          : ''
      const configData = ForgeJobCreateOp.toBinary({
        jobKey: '',
        clusterKey: selectedClusterKey,
        taskDefs: [],
        timestamp: new Date(),
      })
      await openWizard(ForgeJobWizardTypeID, 'forge/job', 'forge/job/', 'Job', {
        initialStep: selectedClusterKey ? 1 : 0,
        initialConfigData: configData,
      })
    } catch {
      const message = 'Could not open a new Job. Try again.'
      setCreationError(message)
      toast.error(message)
    } finally {
      setOpeningAction(null)
    }
  }, [clusterEntities, openWizard])
  const headerActions = useMemo(() => {
    const nextActions: ViewerBarAction[] = []
    if (canCreateJob) {
      nextActions.push({
        id: 'job',
        label: openingAction === 'job' ? 'Opening Job…' : 'Create Job',
        icon: <LuBriefcase className="size-3.5" />,
        variant: 'primary',
        disabled: openingAction !== null,
        onClick: () => {
          void handleCreateJob()
        },
      })
    }
    if (canCreateCluster) {
      nextActions.push({
        id: 'cluster',
        label:
          openingAction === 'cluster' ? 'Opening Cluster…' : 'Create Cluster',
        icon: <LuServer className="size-3.5" />,
        disabled: openingAction !== null,
        onClick: () => {
          void handleCreateCluster()
        },
      })
    }
    return nextActions
  }, [
    canCreateCluster,
    canCreateJob,
    handleCreateCluster,
    handleCreateJob,
    openingAction,
  ])

  const tabs: ForgeViewerTab[] = useMemo(
    () => [
      {
        id: 'overview',
        label: 'Overview',
        content: (
          <div className="space-y-3">
            {openingAction && (
              <ViewerNotice
                testId="forge-dashboard-opening"
                role="status"
                tone="brand"
              >
                {openingAction === 'job'
                  ? 'Opening a new Job…'
                  : 'Opening a new Cluster…'}
              </ViewerNotice>
            )}

            {keptFailure}
            {worldError ? (
              <LoadingCard
                view={{
                  state: 'error',
                  title: 'Forge work unavailable',
                  detail:
                    'This dashboard could not read the work linked to it.',
                  error: 'Try again to reload this dashboard.',
                  onRetry: retryWorld,
                }}
              />
            ) : (
              entitiesLoading &&
              entities.length === 0 && (
                <LoadingCard
                  view={{
                    state: 'loading',
                    title: 'Loading Forge work…',
                    detail:
                      'Reading Jobs, Workers, Clusters and their progress.',
                    progressIndeterminate: true,
                  }}
                />
              )
            )}

            {!worldError && !entitiesLoading && entities.length === 0 && (
              <InfoCard
                icon={<LuLayoutDashboard className="text-brand size-4" />}
                title="No Forge work yet"
              >
                <p className="text-foreground-alt/70 text-xs leading-relaxed">
                  Create a Job to describe the work to do, or create a Cluster
                  to group the Workers that run it.
                </p>
              </InfoCard>
            )}

            {entities.length > 0 && (
              <div className="grid grid-cols-2 gap-3 sm:grid-cols-4">
                {summaryMetrics.map((metric) => (
                  <div
                    key={metric.label}
                    className="border-foreground/6 bg-background-card/30 rounded-lg border p-3"
                  >
                    <div className="text-foreground-alt/60 micro-text mb-1 font-medium tracking-widest uppercase">
                      {metric.label}
                    </div>
                    <div className="text-foreground text-xl font-semibold tabular-nums">
                      {metric.count}
                    </div>
                  </div>
                ))}
              </div>
            )}

            {pendingWorkers.length > 0 && (
              <InfoCard
                icon={<LuPlus className="text-brand size-4" />}
                title={
                  pendingWorkers.length === 1
                    ? 'Worker ready to start'
                    : 'Workers ready to start'
                }
              >
                <p className="text-foreground-alt/70 text-xs leading-relaxed">
                  {pendingWorkers.length === 1
                    ? 'A Worker in this Space is not running yet. Start it to run Forge tasks on this device.'
                    : `${pendingWorkers.length} Workers in this Space are not running yet. Start them to run Forge tasks on this device.`}
                </p>
                <button
                  type="button"
                  onClick={() => {
                    void handleStartWorkers()
                  }}
                  className="border-brand/40 bg-brand/10 hover:border-brand/60 hover:bg-brand/15 text-foreground mt-3 inline-flex h-7 items-center gap-1.5 rounded-md border px-2.5 text-xs font-medium transition duration-150"
                >
                  <LuPlus className="size-3.5" />
                  {pendingWorkers.length === 1
                    ? 'Start worker'
                    : 'Start workers'}
                </button>
              </InfoCard>
            )}

            {entities.length > 0 && (
              <div className="grid gap-3 lg:grid-cols-2">
                <InfoCard
                  icon={<LuBox className="text-foreground-alt/70 size-3.5" />}
                  title="Linked work"
                >
                  <div className="space-y-1.5">
                    {Object.entries(typeCounts).map(([label, count]) => (
                      <div
                        key={label}
                        className="text-foreground-alt/70 flex items-center justify-between gap-3 text-xs"
                      >
                        <span className="min-w-0 break-words">{label}</span>
                        <span className="text-foreground font-medium tabular-nums">
                          {count}
                        </span>
                      </div>
                    ))}
                  </div>
                </InfoCard>

                <InfoCard
                  icon={
                    <LuActivity className="text-foreground-alt/70 size-3.5" />
                  }
                  title="Recent activity"
                >
                  {activityLoading && activityEntries.length === 0 && (
                    <div className="text-foreground-alt/60 flex items-center gap-2 text-xs">
                      <LuActivity className="size-3.5 shrink-0" />
                      <span>Loading recent activity…</span>
                    </div>
                  )}
                  {!activityLoading && activityEntries.length === 0 && (
                    <p className="text-foreground-alt/60 text-xs leading-relaxed">
                      Nothing has happened yet. Changes to Jobs, Tasks and runs
                      show here as they happen.
                    </p>
                  )}
                  {activityEntries.slice(0, 3).map((entry) => (
                    <div
                      key={entry.id}
                      className="border-foreground/6 flex items-start gap-2 border-b py-2 last:border-b-0 last:pb-0"
                    >
                      <LuActivity className="text-foreground-alt/60 mt-0.5 size-3 shrink-0" />
                      <div className="min-w-0">
                        <div className="text-foreground text-xs font-medium">
                          {entry.title}
                        </div>
                        <div className="text-foreground-alt/50 truncate text-xs">
                          {entry.detail}
                        </div>
                      </div>
                    </div>
                  ))}
                </InfoCard>
              </div>
            )}
          </div>
        ),
      },
      {
        id: 'activity',
        label: 'Activity',
        content: (
          <div className="space-y-2">
            {keptFailure}
            {worldError ? (
              <LoadingCard
                view={{
                  state: 'error',
                  title: 'Recent activity unavailable',
                  detail: 'This dashboard could not read its recent work.',
                  error: 'Try again to reload recent activity.',
                  onRetry: retryWorld,
                }}
              />
            ) : activityLoading && activityEntries.length === 0 ? (
              <LoadingCard
                view={{
                  state: 'loading',
                  title: 'Loading recent activity…',
                  detail: 'Reading recent Jobs, Tasks and runs.',
                  progressIndeterminate: true,
                }}
              />
            ) : !activityLoading && activityEntries.length === 0 ? (
              <InfoCard
                icon={
                  <LuActivity className="text-foreground-alt/70 size-3.5" />
                }
                title="No recent activity yet"
              >
                <p className="text-foreground-alt/60 text-xs leading-relaxed">
                  Changes to Jobs, Tasks and runs show here as they happen.
                </p>
              </InfoCard>
            ) : null}
            {activityEntries.map((entry) => {
              const content = (
                <div className="flex min-w-0 flex-1 flex-col gap-0.5">
                  <div className="text-foreground text-xs font-medium">
                    {entry.title}
                  </div>
                  <div className="text-foreground-alt/50 truncate text-xs">
                    {entry.detail}
                  </div>
                  <div className="text-foreground-alt/50 text-xs">
                    <ActivityTime at={entry.timestamp} />
                  </div>
                </div>
              )

              if (entry.objectKey) {
                return (
                  <ForgeEntityLink
                    key={entry.id}
                    objectKey={entry.objectKey}
                    icon={
                      <LuActivity className="text-foreground-alt/60 size-3 shrink-0" />
                    }
                  >
                    {content}
                  </ForgeEntityLink>
                )
              }

              return (
                <div
                  key={entry.id}
                  className="border-foreground/6 bg-background-card/30 flex items-start gap-2 rounded-lg border p-3"
                >
                  <LuActivity className="text-foreground-alt/60 mt-0.5 size-3 shrink-0" />
                  {content}
                </div>
              )
            })}
          </div>
        ),
      },
      {
        id: 'entities',
        label: 'Linked work',
        content: (
          <div className="space-y-2">
            {keptFailure}
            {worldError ? (
              <LoadingCard
                view={{
                  state: 'error',
                  title: 'Forge work unavailable',
                  detail:
                    'This dashboard could not read the work linked to it.',
                  error: 'Try again to reload this dashboard.',
                  onRetry: retryWorld,
                }}
              />
            ) : entitiesLoading && entities.length === 0 ? (
              <LoadingCard
                view={{
                  state: 'loading',
                  title: 'Loading Forge work…',
                  detail: 'Reading linked Jobs, Workers and Clusters.',
                  progressIndeterminate: true,
                }}
              />
            ) : !entitiesLoading && entities.length === 0 ? (
              <InfoCard
                icon={<LuBox className="text-foreground-alt/70 size-3.5" />}
                title="Nothing linked yet"
              >
                <p className="text-foreground-alt/60 text-xs leading-relaxed">
                  Create a Job or a Cluster to see it here.
                </p>
              </InfoCard>
            ) : null}
            {entities.map((entity) => (
              <ForgeEntityLink
                key={entity.objectKey}
                objectKey={entity.objectKey}
                icon={
                  <LuBox className="text-foreground-alt/60 size-3 shrink-0" />
                }
              >
                {entity.typeId && (
                  <StateBadge
                    state={0}
                    labels={{
                      0: entityTypeLabels[entity.typeId] || entity.typeId,
                    }}
                    variant="dot"
                  />
                )}
                <span className="min-w-0 text-sm font-medium break-all">
                  {entity.objectKey}
                </span>
              </ForgeEntityLink>
            ))}
          </div>
        ),
      },
      {
        id: 'bindings',
        label: 'Approvals',
        content: (
          <div className="space-y-2">
            {bindingsError ? (
              <LoadingCard
                view={{
                  state: 'error',
                  title: 'Approvals unavailable',
                  detail: 'Forge could not read which Workers may run here.',
                  error: 'Try again to reload approvals.',
                  onRetry: contentsState.retry,
                }}
              />
            ) : bindingsLoading ? (
              <LoadingCard
                view={{
                  state: 'loading',
                  title: 'Loading approvals…',
                  detail: 'Reading which Workers may run in this Space.',
                  progressIndeterminate: true,
                }}
              />
            ) : bindings.length > 0 ? (
              <ProcessBindingList
                bindings={bindings}
                onToggle={(bindingObjectKey, approved) => {
                  void handleToggle(bindingObjectKey, approved)
                }}
              />
            ) : (
              <InfoCard
                icon={<LuBox className="text-foreground-alt/70 size-3.5" />}
                title="No Workers to approve"
              >
                <p className="text-foreground-alt/60 text-xs leading-relaxed">
                  Workers show here once they are linked, so you can choose
                  which ones run on this device.
                </p>
              </InfoCard>
            )}
          </div>
        ),
      },
    ],
    [
      activityEntries,
      activityLoading,
      bindings,
      bindingsError,
      bindingsLoading,
      contentsState.retry,
      entities,
      entitiesLoading,
      worldError,
      keptFailure,
      retryWorld,
      handleStartWorkers,
      handleToggle,
      openingAction,
      summaryMetrics,
      typeCounts,
      pendingWorkers.length,
    ],
  )

  return (
    <ForgeViewerShell
      icon={<LuLayoutDashboard className="size-4" />}
      title={dashboard?.name || 'Forge Dashboard'}
      tabs={tabs}
      headerActions={headerActions}
      headerStatus={
        creationError ? (
          <ViewerNotice
            testId="forge-dashboard-creation-error"
            role="alert"
            tone="alert"
          >
            {creationError}
          </ViewerNotice>
        ) : undefined
      }
      stateKey={objectKey}
    />
  )
}
