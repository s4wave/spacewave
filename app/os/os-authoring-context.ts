import { createContext } from 'react'

import type { WorkspaceAuthoringService } from '@go/github.com/s4wave/spacewave/os/workspace/authoring_srpc.pb.js'

/**
 * OSAuthoringContext carries the client of the Worker's authoring service,
 * which reads Kconfig catalogs and resolves and saves OS Config drafts. Null
 * means no Worker is reachable: the OS Editor keeps the draft and says so,
 * and never resolves or saves on its own.
 */
export const OSAuthoringContext =
  createContext<WorkspaceAuthoringService | null>(null)
