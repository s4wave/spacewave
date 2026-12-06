import { useCallback, useState } from 'react'

import type { ObjectViewerComponentProps } from '@s4wave/web/object/object.js'
import { getObjectKey } from '@s4wave/web/object/object.js'
import { toast } from '@s4wave/web/ui/toaster.js'
import {
  RebootPolicy,
  type Config as OSSystemConfig,
} from '@go/github.com/s4wave/spacewave/os/system/system.pb.js'
import type { Revision } from '@go/github.com/s4wave/spacewave/os/system/stager/stager.pb.js'
import { MachineOSView } from './MachineOSView.js'

/** MachineOSViewer binds MachineOSView to an os/system Space object. */
export function MachineOSViewer({ objectInfo }: ObjectViewerComponentProps) {
  const objectKey = getObjectKey(objectInfo)
  const [config, setConfig] = useState<OSSystemConfig>({
    objectKey,
    rebootPolicy: RebootPolicy.AUTO_LATEST,
  })
  const [revision] = useState<Revision>({})

  const handlePolicyChange = useCallback((policy: RebootPolicy) => {
    setConfig((prev) => ({ ...prev, rebootPolicy: policy }))
    toast.info('Updated Machine reboot policy')
  }, [])

  const handleRequestReboot = useCallback(() => {
    toast.info('Requested trial reboot')
  }, [])

  const handleOpenConsole = useCallback(() => {
    toast.info('Opening Machine console')
  }, [])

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
