import { downloadURL } from '@s4wave/web/download.js'
import { toast } from '@s4wave/web/ui/toast.js'

/**
 * exportSpace downloads the Space's zip from url. One toast says that the
 * archive is being prepared, then whether its download started, because a
 * large Space takes a while and the browser may save the file silently.
 */
export async function exportSpace(
  spaceName: string,
  url: string,
): Promise<void> {
  const id = toast.loading(`Exporting ${spaceName}`, {
    description: 'Preparing the archive…',
  })
  try {
    await downloadURL(url)
    toast.success(`Exported ${spaceName}`, {
      id,
      description: 'Your browser is saving the zip to your downloads.',
    })
  } catch (err: unknown) {
    console.error('failed to export space', err)
    toast.error('Export failed', {
      id,
      description: 'Space export could not be prepared.',
    })
  }
}
