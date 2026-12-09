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
 */
export function SandboxedViewerFrame({
  title,
  scriptUrl,
  provenance,
  onApprove,
}: SandboxedViewerFrameProps) {
  const decision = evaluateViewerSandboxPolicy(provenance)

  if (decision.mode === 'awaiting-approval') {
    return (
      <section
        aria-label="Shared plugin approval"
        className="text-foreground bg-background-primary flex h-full flex-col items-center justify-center gap-3 p-6 text-center"
      >
        <h3 className="text-sm font-semibold">
          Approve shared Space viewer before running
        </h3>
        <p className="text-foreground-alt max-w-md text-xs leading-relaxed">
          {provenance.pluginId ?? title} was authored in a shared Space.
          Approving runs it inside an isolated frame with access only to this
          object.
        </p>
        <button
          type="button"
          onClick={onApprove}
          className="border-border bg-background-secondary rounded border px-3 py-1.5 text-xs font-medium"
        >
          Approve &amp; Open in Sandbox
        </button>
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
