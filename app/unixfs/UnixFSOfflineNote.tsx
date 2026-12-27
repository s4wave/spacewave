import { LuWifiOff } from 'react-icons/lu'

import { useOnlineStatus } from '@s4wave/web/hooks/useOnlineStatus.js'
import { ViewerNotice } from '@s4wave/web/object/ViewerNotice.js'

/**
 * UnixFSOfflineNote says, beside a read that waits or failed, that this device
 * has no connection. The read itself stays open while offline, since files
 * already on the device still open.
 */
export function UnixFSOfflineNote() {
  const online = useOnlineStatus()
  if (online) return null
  return (
    <ViewerNotice testId="unixfs-offline" role="status" icon={<LuWifiOff />}>
      You’re offline. Spacewave can open only files already on this device.
    </ViewerNotice>
  )
}
