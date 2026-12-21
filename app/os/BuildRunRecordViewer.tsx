import type { ReactNode } from 'react'
import { LuHammer } from 'react-icons/lu'

import {
  BuildRunRecord,
  type BuildRunRecord as BuildRunRecordMsg,
} from '@go/github.com/s4wave/spacewave/os/build/service/service.pb.js'
import type { ObjectQuery } from '@s4wave/sdk/sync/object-query.js'
import { SpaceContainerContext } from '@s4wave/web/contexts/space-container-context.js'
import type { ObjectViewerComponentProps } from '@s4wave/web/object/object.js'
import { getObjectKey } from '@s4wave/web/object/object.js'
import { ViewerBar } from '@s4wave/web/object/ViewerBar.js'
import { useObjectQuery } from '@s4wave/web/sync/useObjectQuery.js'
import { Badge } from '@s4wave/web/ui/badge.js'
import type { BadgeVariant } from '@s4wave/web/ui/badge-variants.js'
import { FactRow } from '@s4wave/web/ui/FactList.js'

import {
  phaseLabel,
  runArtifacts,
  type BuildPhase,
  type BuildPress,
  type BuildRunModel,
} from './build-run.js'
import {
  readRecord,
  recordBlock,
  recordPhase,
  recordPresses,
  type ParentAccess,
  type RecordRead,
} from './build-run-record.js'
import { BuildPanel } from './BuildPanel.js'
import type { OSHostStatus } from './os-host.js'
import type { TaskLogSource } from './step-log.js'
import { OSHostStatusLine } from './OSHostStatusLine.js'
import { useParentBuild } from './useParentBuild.js'
import { useRecordRun } from './useRecordRun.js'

// recordQuery reads the record object's root block. The service stores the
// BuildRunRecord there with no block type registered for the read, so the
// raw block decodes here; null when the object holds no block.
const recordQuery: ObjectQuery<BuildRunRecordMsg | null> = async (
  object,
  signal,
) => {
  using cursor = await object.accessWorldState(undefined, signal)
  const resp = await cursor.unmarshal({}, signal)
  if (!resp.found || !resp.data?.length) return null
  return BuildRunRecord.fromBinary(resp.data)
}

/**
 * BuildRunRecordViewer opens an os/build/run record in its run Space. It
 * reads the record live, checks it against this Space, and follows the run
 * through the OS build service of the OS Config's Space the record names.
 */
export function BuildRunRecordViewer({
  objectInfo,
  worldState,
}: ObjectViewerComponentProps) {
  const objectKey = getObjectKey(objectInfo)
  const { spaceId } = SpaceContainerContext.useContext()
  const res = useObjectQuery(worldState, objectKey, recordQuery)
  const read: RecordRead = res.error
    ? { kind: 'failed', message: res.error.message }
    : res.loading && res.value === null
      ? { kind: 'loading' }
      : readRecord(res.value ?? null, objectKey, spaceId)
  if (read.kind !== 'ok') return <BuildRunRecordView read={read} />
  // Each run is its own model; another run under this key starts over.
  return <RecordBody key={read.rec.runId} rec={read.rec} />
}

// RecordBody follows the run of one checked record.
function RecordBody({ rec }: { rec: BuildRunRecordMsg }) {
  const parent = useParentBuild(rec.parentSpaceId ?? '', rec.deviceKey ?? '')
  const run = useRecordRun(parent.service, rec)
  const service = !!parent.service && parent.access !== 'none'
  const phase = recordPhase(run.model, rec, parent.access, service)
  return (
    <BuildRunRecordView
      read={{ kind: 'ok', rec }}
      run={{
        model: run.model,
        phase,
        presses: recordPresses(run.model, phase, rec, parent.access, service),
        access: parent.access,
        problem: parent.problem,
        host: parent.host,
        logs: parent.service ?? undefined,
        onCancel: () => run.dispatch({ type: 'cancelRequested' }),
        onFiles: () => run.dispatch({ type: 'filesRequested' }),
        onArtifact: (artifact) =>
          run.dispatch({ type: 'artifactChosen', artifact }),
        onReconnect: run.rewatch,
      }}
    />
  )
}

/** RecordRunView is the followed run a checked record shows. */
interface RecordRunView {
  model: BuildRunModel
  phase: BuildPhase
  presses: Set<BuildPress>
  access: ParentAccess
  problem?: string
  // host is the run's host, which the viewer reaches and never replaces.
  host?: OSHostStatus
  // logs streams a step's live log through the run's build service.
  logs?: TaskLogSource
  onCancel: () => void
  onFiles: () => void
  // onArtifact shows another output tree's files; copies stay in the editor.
  onArtifact: (artifact: string) => void
  onReconnect?: () => void
}

/** BuildRunRecordViewProps draw one record read and, once checked, its run. */
export interface BuildRunRecordViewProps {
  read: RecordRead
  // run is set exactly when read is ok.
  run?: RecordRunView
}

/**
 * BuildRunRecordView draws a build run record: its read, then the run in
 * the OS Editor's Build view with only the presses this viewer allows.
 */
export function BuildRunRecordView({ read, run }: BuildRunRecordViewProps) {
  if (read.kind !== 'ok' || !run)
    return (
      <Shell description={readText(read)}>
        <p
          role={read.kind === 'loading' ? 'status' : 'alert'}
          className="text-foreground-alt text-xs"
        >
          {readText(read)}
        </p>
      </Shell>
    )
  const rec = read.rec
  const none = () => {}
  return (
    <Shell
      state={
        <Badge variant={phaseVariant(run.phase)}>{phaseLabel[run.phase]}</Badge>
      }
      description={`${rec.workspaceKey || 'OS Config'}, saved revision ${String(rec.workspaceRevision ?? 0n)}`}
      notice={
        run.host && (
          <OSHostStatusLine
            status={run.host}
            scope="run"
            className="border-foreground/6 viewer-inset-x border-b py-1.5 text-xs"
          />
        )
      }
      facts={
        <>
          <FactRow label="Run" value={rec.runId ?? ''} />
          <FactRow label="OS Config" value={rec.workspaceKey ?? ''} />
          <FactRow label="OS Config Space" value={rec.parentSpaceId ?? ''} />
          <FactRow label="Run Space" value={rec.childSpaceId ?? ''} />
          <FactRow
            label="Recorded"
            value={rec.createdAt?.toISOString() ?? ''}
            kind="text"
          />
        </>
      }
    >
      <BuildPanel
        model={run.model}
        phase={run.phase}
        savedRevision={rec.workspaceRevision ?? 0n}
        presses={run.presses}
        block={recordBlock(rec, run.access, run.problem)}
        writer={false}
        host={hostName(run.host)}
        hostKey={rec.deviceKey ?? ''}
        logs={run.logs}
        mode={rec.mode ?? 0}
        artifacts={runArtifacts(run.model.run)}
        onArtifact={run.onArtifact}
        onMode={none}
        onPlan={none}
        onStart={none}
        onCancel={run.onCancel}
        onFiles={run.onFiles}
        onPromote={none}
        onOpen={none}
        onReconnect={run.onReconnect}
      />
    </Shell>
  )
}

// hostName is the run host's Device label once the viewer reads it.
function hostName(status?: OSHostStatus): string {
  return status && 'host' in status ? status.host.label : ''
}

// readText states a record read that shows no run.
function readText(read: RecordRead): string {
  switch (read.kind) {
    case 'loading':
      return 'Reading the run record.'
    case 'missing':
      return 'This object holds no run record.'
    case 'failed':
      return `Could not read the run record: ${read.message}`
    case 'refused':
      return read.reason
    case 'ok':
      return 'Reading the build.'
  }
}

// phaseVariant colors the phase chip as the OS Editor colors its build.
function phaseVariant(phase: BuildPhase): BadgeVariant {
  switch (phase) {
    case 'succeeded':
      return 'success'
    case 'failed':
    case 'accessDenied':
    case 'workerLost':
      return 'conflict'
    case 'unreachable':
    case 'planned':
    case 'outdated':
    case 'canceled':
    case 'stale':
      return 'outline'
    default:
      return 'muted'
  }
}

// Shell frames the viewer as the OS Editor frames its views, with a notice
// line under the bar.
function Shell(props: {
  description: string
  state?: ReactNode
  facts?: ReactNode
  notice?: ReactNode
  children?: ReactNode
}) {
  return (
    <div className="bg-background-primary flex h-full w-full flex-col">
      <ViewerBar
        icon={<LuHammer />}
        title="Build run"
        state={props.state}
        description={<span>{props.description}</span>}
        details={
          props.facts ? { label: 'Build run', facts: props.facts } : undefined
        }
      />
      {props.notice}
      <div className="viewer-inset min-h-0 flex-1 overflow-y-auto">
        {props.children}
      </div>
    </div>
  )
}
