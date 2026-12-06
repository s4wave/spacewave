import { ForgeJobCreateOp } from '@s4wave/core/forge/job/job.pb.js'
import type { SkiffOSWorkspace } from '@go/github.com/s4wave/spacewave/os/workspace/workspace.pb.js'

/** BuildSubmission describes the Forge job operation generated from an OS Config. */
export interface BuildSubmission {
  jobKey: string
  opId: string
  opData: Uint8Array
  summary: string
}

/**
 * buildWorkspaceForgeOp turns a SkiffOSWorkspace into a ForgeJobCreateOp
 * so clicking Build in OSEditorView submits a real Forge build Flowgraph.
 */
export function buildWorkspaceForgeOp(
  workspace: SkiffOSWorkspace,
  workspaceKey: string,
  clusterKey = 'forge/cluster/default',
): BuildSubmission {
  const safeName =
    (workspace.name || workspaceKey.split('/').pop() || 'spacewave-os')
      .toLowerCase()
      .replace(/[^a-z0-9-]+/g, '-')
      .replace(/^-+|-+$/g, '') || 'spacewave-os'
  const jobKey = `forge/job/os-build-${safeName}`
  const layers = (workspace.layers ?? [])
    .map((layer) => layer.name)
    .filter((name): name is string => Boolean(name))
  const tasks = [
    { name: `build-os-${workspace.board || 'virt-qemu'}` },
    ...(workspace.rehearse ? [{ name: 'rehearse-qemu' }] : []),
    ...(workspace.requireApproval ? [{ name: 'approval-gate' }] : []),
  ]
  const opData = ForgeJobCreateOp.toBinary({
    jobKey,
    clusterKey,
    taskDefs: tasks,
    timestamp: new Date(),
  })
  const layerLabel = layers.length > 0 ? layers.join(' + ') : 'base'
  return {
    jobKey,
    opId: 'spacewave/forge/job/create',
    opData,
    summary: `Building ${workspace.board || 'virt/qemu'} (${layerLabel})`,
  }
}
