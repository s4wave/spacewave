import { useCallback, useMemo } from 'react'

import type { ObjectViewerComponentProps } from '@s4wave/web/object/object.js'
import { getObjectKey } from '@s4wave/web/object/object.js'
import { SpaceContainerContext } from '@s4wave/web/contexts/space-container-context.js'
import { useObjectQuery } from '@s4wave/web/sync/useObjectQuery.js'
import { RebootPolicy } from '@go/github.com/s4wave/spacewave/os/system/system.pb.js'
import type { Revision } from '@go/github.com/s4wave/spacewave/os/system/stager/stager.pb.js'
import { MachineOSView } from './MachineOSView.js'
import {
  decodeOSSystemConfig,
  decodeStagerRevision,
  revisionKeyForSystem,
} from './machine-revision.js'

// The viewer has no typed handle that can perform either Machine action: the
// reboot policy is the reboot_policy parameter of the Machine's System
// Flowgraph node, and Stager.RequestReboot is served only on the Machine's
// own Device. Both controls stay disabled and show these reasons.
const policyUnavailableReason =
  "Set reboot_policy on this Machine's System node in its Flowgraph to change it."
const rebootUnavailableReason =
  'Reboot approval runs only on the Machine, and this view cannot reach it.'

const queryRawBytes = async (obj: {
  readBytes?: () => Promise<Uint8Array | null>
}): Promise<Uint8Array | null> => {
  if (!obj.readBytes) return null
  return (await obj.readBytes()) ?? null
}

/** MachineOSViewer binds MachineOSView to live os/system and stager.Revision streams. */
export function MachineOSViewer({
  objectInfo,
  worldState,
}: ObjectViewerComponentProps) {
  const objectKey = getObjectKey(objectInfo)
  const { navigateToObjects } = SpaceContainerContext.useContext()

  const configResource = useObjectQuery<Uint8Array | null>(
    worldState,
    objectKey,
    queryRawBytes as never,
  )
  const revisionResource = useObjectQuery<Uint8Array | null>(
    worldState,
    revisionKeyForSystem(objectKey),
    queryRawBytes as never,
  )

  const config = useMemo(
    () =>
      configResource.value
        ? decodeOSSystemConfig(configResource.value, objectKey)
        : {
            objectKey,
            rebootPolicy: RebootPolicy.AUTO_LATEST,
          },
    [configResource.value, objectKey],
  )
  const revision = useMemo<Revision>(
    () =>
      revisionResource.value
        ? decodeStagerRevision(revisionResource.value)
        : {},
    [revisionResource.value],
  )

  const handleOpenConsole = useCallback(() => {
    navigateToObjects([`${objectKey}/console`])
  }, [navigateToObjects, objectKey])

  return (
    <MachineOSView
      machineName={objectKey.split('/').pop() || 'Machine'}
      config={config}
      revision={revision}
      services={[]}
      policyUnavailableReason={policyUnavailableReason}
      rebootUnavailableReason={rebootUnavailableReason}
      onOpenConsole={handleOpenConsole}
    />
  )
}
