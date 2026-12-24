import { LuShieldQuestion } from 'react-icons/lu'

import { ApprovalExpired } from '@s4wave/web/ui/ApprovalExpired.js'
import { ErrorState } from '@s4wave/web/ui/ErrorState.js'

import {
  evaluateViewerSandboxPolicy,
  type ViewerProvenance,
} from './viewer-sandbox-policy.js'

export interface SandboxedViewerFrameProps {
  title: string
  scriptUrl: string
  provenance: ViewerProvenance
  onApprove?: () => void
}

/**
 * SandboxedViewerFrame enforces ViewerSandboxPolicy (D1) for shared multi-user
 * Space plugins: shows an explicit approval gate before loading, and mounts
 * approved viewers inside an opaque-origin iframe (`sandbox="allow-scripts"`).
 * A viewer without a script has nothing to approve or load, so it shows an
 * error instead of a blank frame.
 */
export function SandboxedViewerFrame({
  title,
  scriptUrl,
  provenance,
  onApprove,
}: SandboxedViewerFrameProps) {
  const decision = evaluateViewerSandboxPolicy(provenance)

  if (!scriptUrl) {
    return (
      <div className="bg-background-primary flex h-full items-center justify-center p-6">
        <ErrorState
          title={`Can't open ${title}`}
          message="This viewer has no script to load."
        />
      </div>
    )
  }

  if (decision.mode === 'awaiting-approval') {
    // The gate asks once and has one answer, opening the viewer in its
    // frame; leaving the object is the way to decline.
    return (
      <section
        aria-label="Shared plugin approval"
        className="text-foreground bg-background-primary flex h-full flex-col items-center justify-center p-6"
      >
        <div className="w-full max-w-md">
          <ApprovalExpired
            title="Approve shared Space viewer before running"
            icon={<LuShieldQuestion />}
            detail={`${provenance.pluginId ?? title} runs inside an isolated frame with access only to this object.`}
            why="Authored in a shared Space"
            status="waiting"
            onApprove={onApprove}
          />
        </div>
      </section>
    )
  }

  return (
    <iframe
      title={title}
      src={scriptUrl}
      sandbox={decision.sandboxAttr}
      referrerPolicy="no-referrer"
      className="h-full w-full border-0"
    />
  )
}
