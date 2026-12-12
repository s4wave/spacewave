import { useCallback, useMemo, useState } from 'react'

import type { ObjectViewerComponentProps } from '@s4wave/web/object/object.js'
import { getObjectKey } from '@s4wave/web/object/object.js'
import { SpaceContainerContext } from '@s4wave/web/contexts/space-container-context.js'
import { useObjectQuery } from '@s4wave/web/sync/useObjectQuery.js'
import { toast } from '@s4wave/web/ui/toast.js'
import {
  Config as OSSystemConfig,
  RebootPolicy,
  type Config as OSSystemConfigMsg,
} from '@go/github.com/s4wave/spacewave/os/system/system.pb.js'
import type { Revision } from '@go/github.com/s4wave/spacewave/os/system/stager/stager.pb.js'
import { RequestRebootRequest } from '@go/github.com/s4wave/spacewave/os/system/stager/stager.pb.js'
import { MachineOSView } from './MachineOSView.js'
import {
  decodeOSSystemConfig,
  decodeStagerRevision,
  revisionKeyForSystem,
} from './machine-revision.js'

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

  const decodedConfig = useMemo(
    () =>
      configResource.value
        ? decodeOSSystemConfig(configResource.value, objectKey)
        : {
            objectKey,
            rebootPolicy: RebootPolicy.AUTO_LATEST,
          },
    [configResource.value, objectKey],
  )
  const [draftConfig, setDraftConfig] = useState<{
    source: Uint8Array | null | undefined
    value: OSSystemConfigMsg
  } | null>(null)
  const config =
    draftConfig && draftConfig.source === configResource.value
      ? draftConfig.value
      : decodedConfig
  const revision = useMemo<Revision>(
    () =>
      revisionResource.value
        ? decodeStagerRevision(revisionResource.value)
        : {},
    [revisionResource.value],
  )

  const handlePolicyChange = useCallback(
    (policy: RebootPolicy) => {
      const next: OSSystemConfigMsg = { ...config, rebootPolicy: policy }
      setDraftConfig({ source: configResource.value, value: next })
      const engine = worldState?.value?.getEngine?.() as
        | {
            applyOps?: (
              ops: Array<{ opId: string; opData: Uint8Array }>,
            ) => Promise<unknown>
          }
        | undefined
      if (engine?.applyOps) {
        void engine.applyOps([
          {
            opId: 'spacewave/os/system/set-config',
            opData: OSSystemConfig.toBinary(next),
          },
        ])
      }
      toast.info('Updated Machine reboot policy')
    },
    [config, configResource.value, worldState],
  )

  const handleRequestReboot = useCallback(() => {
    const engine = worldState?.value?.getEngine?.() as
      | {
          applyOps?: (
            ops: Array<{ opId: string; opData: Uint8Array }>,
          ) => Promise<unknown>
        }
      | undefined
    if (engine?.applyOps) {
      void engine.applyOps([
        {
          opId: 'spacewave/os/system/request-reboot',
          opData: RequestRebootRequest.toBinary({}),
        },
      ])
    }
    toast.info('Requested trial reboot')
  }, [worldState])

  const handleOpenConsole = useCallback(() => {
    navigateToObjects([`${objectKey}/console`])
  }, [navigateToObjects, objectKey])

  return (
    <MachineOSView
      machineName={objectKey.split('/').pop() || 'Machine'}
      config={config}
      revision={revision}
      services={[]}
      onPolicyChange={handlePolicyChange}
      onRequestReboot={handleRequestReboot}
      onOpenConsole={handleOpenConsole}
    />
  )
}
