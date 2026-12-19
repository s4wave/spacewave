import { useState } from 'react'

import type { Resource } from '@aptre/bldr-sdk/hooks/useResource.js'
import { useStreamingResource } from '@aptre/bldr-sdk/hooks/useStreamingResource.js'
import type { BuildMode } from '@go/github.com/s4wave/spacewave/os/build/service/service.pb.js'
import { DeviceTypeID } from '@s4wave/sdk/device/device_typeid.pb.js'
import type { IWorldState } from '@s4wave/sdk/world/world-state.js'
import { useWorldQuery } from '@s4wave/web/hooks/useWorldQuery.js'

import { watchWorkerDevices } from '../scene/worker-devices.js'
import {
  buildPresses,
  defaultMode,
  planBlock,
  planRequest,
  promoteGranted,
  promoteTarget,
  runArtifacts,
  type BuildDevice,
  type DeviceList,
} from './build-run.js'
import { BuildPanel } from './BuildPanel.js'
import type { BuildRunSession } from './useBuildRun.js'

/** OSBuildViewProps binds the Build view to one OS Config's build session. */
export interface OSBuildViewProps {
  session: BuildRunSession
  worldState: Resource<IWorldState>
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
 * OSBuildView is the OS Editor's Build view. It lists this Space's Devices
 * while it shows, offers those with a Forge Worker, and turns each press into
 * a model event that useBuildRun sends. The build service checks that the
 * Device is approved for sandboxed builds; a refusal shows as Access denied.
 * Cost while shown: one Device list watch and one availability watch per
 * Device.
 */
export function OSBuildView(p: OSBuildViewProps) {
  const { session } = p
  const [chosen, setChosen] = useState('')
  const [mode, setMode] = useState<BuildMode>(defaultMode)

  // List the Space's Devices, then watch each for its Forge Worker.
  const listed = useWorldQuery(
    p.worldState,
    (world, signal) => world.listObjectsWithType(DeviceTypeID, signal),
    [],
  )
  const keys = listed.value
  const watched = useStreamingResource(
    p.worldState,
    (world, signal) => watchWorkerDevices(world, keys ?? [], signal),
    [keys],
  )
  const devices = deviceList(keys, watched.value?.devices, listed.error)

  // Keep the chosen Device while it offers a Worker, else take the first.
  const workers =
    devices.state === 'loaded' ? devices.items.filter((d) => d.worker) : []
  const deviceKey = workers.some((d) => d.key === chosen)
    ? chosen
    : (workers[0]?.key ?? '')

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
      devices={devices}
      deviceKey={deviceKey}
      mode={mode}
      target={target}
      onDevice={setChosen}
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

// deviceList states the read of the Space's Devices for the plan form.
function deviceList(
  keys: string[] | null | undefined,
  read: Record<string, { label: string; worker: boolean }> | undefined,
  err: Error | null | undefined,
): DeviceList {
  if (err) return { state: 'failed', message: err.message }
  if (!keys || !read) return { state: 'loading' }
  const items: BuildDevice[] = keys.map((key) => ({
    key,
    label: read[key]?.label ?? key,
    worker: read[key]?.worker ?? false,
  }))
  return { state: 'loaded', items }
}
