import { useCallback, useMemo, useRef, useState } from 'react'

import type { ObjectViewerComponentProps } from '@s4wave/web/object/object.js'
import { getObjectKey } from '@s4wave/web/object/object.js'
import { SpaceContainerContext } from '@s4wave/web/contexts/space-container-context.js'
import { useObjectQuery } from '@s4wave/web/sync/useObjectQuery.js'
import { toast } from '@s4wave/web/ui/toast.js'
import {
  SkiffOSWorkspace,
  type SkiffOSWorkspace as SkiffOSWorkspaceMsg,
} from '@go/github.com/s4wave/spacewave/os/workspace/workspace.pb.js'
import { OSEditorView, type OSEditorBuildState } from './OSEditorView.js'
import { buildWorkspaceForgeOp } from './workspace-build.js'

const decodeWorkspaceQuery = async (obj: {
  readBytes?: () => Promise<Uint8Array | null>
}): Promise<SkiffOSWorkspaceMsg | null> => {
  if (!obj.readBytes) return null
  const bytes = await obj.readBytes()
  if (!bytes || bytes.length === 0) return null
  try {
    return SkiffOSWorkspace.fromBinary(bytes)
  } catch {
    return null
  }
}

/** OSWorkspaceViewer binds OSEditorView to a live os/workspace Space object. */
export function OSWorkspaceViewer({
  objectInfo,
  worldState,
}: ObjectViewerComponentProps) {
  const objectKey = getObjectKey(objectInfo)
  const { navigateToObjects } = SpaceContainerContext.useContext()
  const liveWorkspace = useObjectQuery(
    worldState,
    objectKey,
    decodeWorkspaceQuery as never,
  )

  const [draft, setDraft] = useState<{
    source: SkiffOSWorkspaceMsg | null
    value: SkiffOSWorkspaceMsg
  } | null>(null)
  const workspace = useMemo<SkiffOSWorkspaceMsg>(
    () =>
      draft && draft.source === (liveWorkspace.value ?? null)
        ? draft.value
        : (liveWorkspace.value ?? {
            name: objectKey.split('/').pop() || 'Spacewave OS',
            board: 'virt/qemu',
            layers: [{ name: 'spacewave/os', sourceObjectKey: 'os/skiffos' }],
            packageTrees: [],
            rehearse: false,
            requireApproval: false,
            sealedAppliance: false,
          }),
    [draft, liveWorkspace.value, objectKey],
  )
  const setWorkspace = useCallback(
    (next: SkiffOSWorkspaceMsg) => {
      setDraft({ source: liveWorkspace.value ?? null, value: next })
    },
    [liveWorkspace.value],
  )
  const [buildState, setBuildState] = useState<OSEditorBuildState>({
    kind: 'idle',
  })
  const activeJobKeyRef = useRef('')

  const handleBuild = useCallback(() => {
    const submission = buildWorkspaceForgeOp(workspace, objectKey)
    activeJobKeyRef.current = submission.jobKey
    setBuildState({ kind: 'building', step: submission.summary })

    const engine = worldState?.value?.getEngine?.() as
      | {
          applyOps?: (
            ops: Array<{ opId: string; opData: Uint8Array }>,
          ) => Promise<unknown>
        }
      | undefined
    if (engine?.applyOps) {
      void engine
        .applyOps([{ opId: submission.opId, opData: submission.opData }])
        .then(() => {
          setBuildState({
            kind: 'succeeded',
            revision: submission.jobKey,
          })
          toast.success(`Submitted Forge build ${submission.jobKey}`)
        })
        .catch((err: unknown) => {
          const msg =
            err instanceof Error ? err.message : 'Build submission failed'
          setBuildState({ kind: 'failed', message: msg })
          toast.error(msg)
        })
      return
    }
    toast.info(`Started build for ${workspace.name || objectKey}`)
  }, [objectKey, workspace, worldState])

  const handleViewFlowgraph = useCallback(() => {
    navigateToObjects([
      activeJobKeyRef.current || workspace.releaseObjectKey || objectKey,
    ])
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
