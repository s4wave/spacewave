import type { ObjectViewerComponentProps } from '@s4wave/web/object/object.js'
import { getObjectKey } from '@s4wave/web/object/object.js'

/**
 * An os/release holds an authorization over an object reference. Until the
 * signed object resolves to a verified disk image, no device or export action
 * can accept it. Never encode the release key as the image payload.
 */
export function FlashWizardViewer({ objectInfo }: ObjectViewerComponentProps) {
  return (
    <section
      aria-label="Flash Spacewave OS"
      className="bg-background-primary flex h-full min-h-0 flex-col gap-4 overflow-y-auto p-4 text-sm"
    >
      <h2 className="border-b pb-3 font-medium">Flash Spacewave OS</h2>
      <div
        role="status"
        className="flex max-w-xl flex-col gap-2 rounded border p-4"
      >
        <strong>No verified disk image available</strong>
        <p className="break-all">{getObjectKey(objectInfo)}</p>
        <p>
          This release references an image. Writing a card and exporting an
          image are unavailable until the image can be loaded and verified.
        </p>
      </div>
    </section>
  )
}
