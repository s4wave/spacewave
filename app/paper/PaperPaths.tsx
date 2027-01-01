import { LuServer } from 'react-icons/lu'

import type { PaperPath } from './paper-path.js'
import { PaperRows } from './PaperRows.js'

/** PaperPaths lists the Devices that reach a machine, best first. */
export function PaperPaths({ paths }: { paths: PaperPath[] }) {
  return (
    <PaperRows
      heading="Devices"
      icon={<LuServer className="text-foreground-alt" />}
      rows={paths.map((path) => ({
        key: path.key,
        title: path.device,
        note: path.note,
        chip: path.chip,
      }))}
      empty="No Device reaches it. One on its network connects by itself."
    />
  )
}
