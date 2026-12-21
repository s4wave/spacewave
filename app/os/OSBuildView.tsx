import { use, useState } from 'react'

import type { BuildMode } from '@go/github.com/s4wave/spacewave/os/build/service/service.pb.js'

import {
  buildPresses,
  defaultMode,
  planBlock,
  planRequest,
  promoteGranted,
  promoteTarget,
  runArtifacts,
} from './build-run.js'
import { BuildPanel } from './BuildPanel.js'
import { OSBuildContext } from './os-build-context.js'
import type { OSHostDevice } from './os-host.js'
import type { BuildRunSession } from './useBuildRun.js'

/** OSBuildViewProps binds the Build view to one OS Config's build session. */
export interface OSBuildViewProps {
  session: BuildRunSession
  // host is the OS Config's linked OS host, which plans and runs its builds;
  // undefined while none is linked.
  host?: OSHostDevice
  workspaceKey: string
  // service is whether this Space mounts an OS build service client.
  service: boolean
  writer: boolean
  // saved is a saved OS Config with no draft or save in flight.
  saved: boolean
  // roleOutputs is true for a Spacewave OS Config, whose runs hand off
  // system source outputs a plan grants copy targets for.
  roleOutputs: boolean
  onViewObject: (key: string) => void
}

/**
 * OSBuildView is the OS Editor's Build view. It builds on the OS Config's
 * linked OS host, which the picker above chose, and turns each press into a
 * model event that useBuildRun sends. The build service checks that the host
 * is approved for sandboxed builds; a refusal shows as Access denied. It
 * reads nothing itself.
 */
export function OSBuildView(p: OSBuildViewProps) {
  const { session } = p
  const [mode, setMode] = useState<BuildMode>(defaultMode)
  const deviceKey = p.host?.key ?? ''
  // The build service also streams each step's live log.
  const logs = use(OSBuildContext) ?? undefined

  const gate = {
    service: p.service && !session.missing,
    writer: p.writer,
    saved: p.saved,
    deviceKey,
  }
  const presses = buildPresses(session.model, session.phase, gate)
  // A tree without a target, or one the run's plan did not grant, offers
  // no copy; the service would refuse it.
  const target = promoteTarget(p.workspaceKey, session.model.artifact)
  const granted = promoteGranted(session.model.run, target)
  if (!granted) presses.delete('promote')
  const { dispatch } = session

  return (
    <BuildPanel
      model={session.model}
      phase={session.phase}
      savedRevision={session.savedRevision}
      presses={presses}
      block={session.missing ?? planBlock(session.phase, gate)}
      writer={p.writer}
      host={p.host?.label ?? ''}
      hostKey={deviceKey}
      logs={logs}
      mode={mode}
      target={target}
      onMode={setMode}
      onPlan={() =>
        dispatch({
          type: 'planRequested',
          request: planRequest(
            p.workspaceKey,
            session.savedRevision,
            { deviceKey, mode },
            session.model.ref?.runId,
            p.roleOutputs,
          ),
        })
      }
      onStart={() =>
        dispatch({
          type: 'startRequested',
          savedRevision: session.savedRevision,
        })
      }
      onReconnect={session.rewatch}
      onCancel={() => dispatch({ type: 'cancelRequested' })}
      artifacts={runArtifacts(session.model.run)}
      onArtifact={(artifact) => dispatch({ type: 'artifactChosen', artifact })}
      onFiles={() => dispatch({ type: 'filesRequested' })}
      onPromote={() => {
        if (target && granted) dispatch({ type: 'promoteRequested', target })
      }}
      onOpen={p.onViewObject}
    />
  )
}
