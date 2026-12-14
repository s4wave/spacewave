import { useStreamingResource } from '@aptre/bldr-sdk/hooks/useStreamingResource.js'
import { useAccessTypedHandle } from '@s4wave/web/hooks/useAccessTypedHandle.js'
import type { ObjectViewerComponentProps } from '@s4wave/web/object/object.js'
import { getObjectKey } from '@s4wave/web/object/object.js'
import { useObjectName } from '@s4wave/web/object/object-viewer-context.js'
import { ViewerStatus } from '@s4wave/web/object/ViewerStatus.js'
import { resourceStatus } from '@s4wave/web/object/viewer-status.js'
import { ViewerBar } from '@s4wave/web/object/ViewerBar.js'
import { useCallback } from 'react'
import { LuUsers } from 'react-icons/lu'
import { ViewerSectionHeading } from '@s4wave/web/object/ViewerNotice.js'

import { OrgHandle } from '@s4wave/sdk/org/org.js'
import type { OrgState } from '@s4wave/sdk/org/org.pb.js'
import { OrgStateTypeID } from '@s4wave/sdk/org/org_typeid.pb.js'

// OrgViewer displays organization state from the typed resource: its name,
// which wraps rather than passing the pane edge, over a Members heading with
// the member count and each member's account and role.
export function OrgViewer({
  objectInfo,
  worldState,
}: ObjectViewerComponentProps) {
  const objectKey = getObjectKey(objectInfo)

  const handle = useAccessTypedHandle(
    worldState,
    objectKey,
    OrgHandle,
    OrgStateTypeID,
  )

  const streamFactory = useCallback(
    (h: OrgHandle, signal: AbortSignal) => h.watchOrgState(signal),
    [],
  )

  const stateResource = useStreamingResource(handle, streamFactory, [])
  const state: OrgState | undefined = stateResource.value ?? undefined
  useObjectName(state?.displayName)
  const status = state
    ? null
    : resourceStatus('the organization', stateResource)

  return (
    <div className="bg-background-primary flex h-full w-full flex-col">
      <ViewerBar title="Organization" />
      {status ? (
        <div className="min-h-0 flex-1">
          <ViewerStatus {...status} />
        </div>
      ) : (
        <div className="min-h-0 min-w-0 flex-1 overflow-y-auto">
          {state && (
            <>
              <h2 className="viewer-inset text-foreground text-lg font-semibold break-words">
                {state.displayName || 'Untitled organization'}
              </h2>
              <ViewerSectionHeading
                icon={<LuUsers />}
                count={state.members?.length ?? 0}
              >
                Members
              </ViewerSectionHeading>
              {state.members?.length ? (
                <ul className="viewer-inset-x pb-2">
                  {state.members.map((member) => (
                    <li
                      key={member.accountId}
                      className="flex min-w-0 flex-wrap items-baseline gap-x-2 py-1 text-xs"
                    >
                      <span className="text-foreground min-w-0 font-mono break-all">
                        {member.accountId || 'Unknown member'}
                      </span>
                      {member.displayRole && (
                        <span className="text-foreground-alt/70">
                          {member.displayRole}
                        </span>
                      )}
                    </li>
                  ))}
                </ul>
              ) : (
                <p className="viewer-inset-x text-foreground-alt py-1 text-xs">
                  No members yet.
                </p>
              )}
            </>
          )}
        </div>
      )}
    </div>
  )
}
