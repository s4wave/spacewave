import { useCallback, useState } from 'react'

import type { ObjectViewerComponentProps } from '@s4wave/web/object/object.js'
import { getObjectKey } from '@s4wave/web/object/object.js'
import { SpaceContainerContext } from '@s4wave/web/contexts/SpaceContainerContext.js'
import { toast } from '@s4wave/web/ui/toaster.js'
import type { SkiffOSWorkspace } from '@go/github.com/s4wave/spacewave/os/workspace/workspace.pb.js'
import { OSEditorView, type OSEditorBuildState } from './OSEditorView.js'

/** OSWorkspaceViewer binds OSEditorView to an os/workspace Space object. */
export function OSWorkspaceViewer({ objectInfo }: ObjectViewerComponentProps) {
  const objectKey = getObjectKey(objectInfo)
  const { navigateToObjects } = SpaceContainerContext.useContext()

  const [workspace, setWorkspace] = useState<SkiffOSWorkspace>({
    name: objectKey.split('/').pop() || 'Spacewave OS',
    board: 'virt/qemu',
    layers: [{ name: 'spacewave/os', sourceObjectKey: 'os/skiffos' }],
    packageTrees: [],
    rehearse: false,
    requireApproval: false,
    sealedAppliance: false,
  })
  const [buildState, setBuildState] = useState<OSEditorBuildState>({
    kind: 'idle',
  })

  const handleBuild = useCallback(() => {
    setBuildState({ kind: 'building', step: 'Preparing build Flowgraph' })
    toast.info(`Started build for ${workspace.name || objectKey}`)
  }, [objectKey, workspace.name])

  const handleViewFlowgraph = useCallback(() => {
    navigateToObjects([workspace.releaseObjectKey || objectKey])
  }, [navigateToObjects, objectKey, workspace.releaseObjectKey])

  return (
    <OSEditorView
      workspace={workspace}
      buildState={buildState}
      onChange={setWorkspace}
      onBuild={handleBuild}
      onViewFlowgraph={handleViewFlowgraph}
    />
  )
}
