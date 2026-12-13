import { useResourceValue } from '@aptre/bldr-sdk/hooks/useResource.js'

import { SpaceStorageMove } from '@s4wave/app/session/storage/SpaceStorageMove.js'
import { SpaceUploadStatus } from '@s4wave/app/session/storage/SpaceUploadStatus.js'
import {
  formatStorageLocation,
  guessStoragePreset,
} from '@s4wave/app/session/storage/storage-backend.js'
import type { StorageBackendInfo } from '@s4wave/sdk/session/session.pb.js'
import { SpaceContainerContext } from '@s4wave/web/contexts/space-container-context.js'
import { SessionContext } from '@s4wave/web/contexts/SessionContext.js'
import { useSessionInfo } from '@s4wave/web/hooks/useSessionInfo.js'

// SpaceStorageCard is the row of the storage card that says where the Space
// stores its data and moves the data to another of the account's storage
// backends.
export function SpaceStorageCard({
  backends,
}: {
  backends: StorageBackendInfo[]
}) {
  const { spaceId } = SpaceContainerContext.useContext()
  const session = useResourceValue(SessionContext.useContext())
  const { isCloud } = useSessionInfo(session)

  const placed = backends.find((b) =>
    b.placedSpaces?.some((space) => space.spaceId === spaceId),
  )?.backend
  return (
    <div
      className="min-w-0 space-y-2 px-3.5 py-3 text-xs"
      data-testid="space-storage"
    >
      <div className="min-w-0">
        <h3 className="text-foreground font-medium break-words select-none">
          {placed
            ? `Stored in ${placed.displayName}`
            : "Stored in the account's own storage"}
        </h3>
        {placed && (
          <p
            className="text-foreground-alt/60 mt-0.5 truncate"
            title={formatStorageLocation(placed.s3)}
          >
            {formatStorageLocation(placed.s3)}
          </p>
        )}
      </div>
      {placed && (
        <>
          {isCloud && (
            <p
              className="text-foreground-alt/60 leading-relaxed"
              data-testid="space-storage-cloud-byo-note"
            >
              People you invite download this Space straight from your devices,
              so keep one of them online.
            </p>
          )}
          <SpaceUploadStatus
            sharedObjectId={spaceId}
            preset={guessStoragePreset(placed.s3)}
          />
        </>
      )}
      <SpaceStorageMove
        sharedObjectId={spaceId}
        placedId={placed?.id ?? ''}
        backends={backends}
      />
    </div>
  )
}
