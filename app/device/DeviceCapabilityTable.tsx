import { useCallback, useMemo } from 'react'
import { LuBlocks, LuFolderOpen, LuPrinter } from 'react-icons/lu'

import {
  type DeviceCapability,
  DeviceCapabilityState,
} from '@s4wave/sdk/device/device.pb.js'
import { ViewerSectionHeading } from '@s4wave/web/object/ViewerNotice.js'
import { type ListItem, useListState } from '@s4wave/web/ui/list/index.js'
import { Table, type TableColumn } from '@s4wave/web/ui/table/Table.js'

import { isBrowsableCheckoutRoot } from './checkout-root.js'
import { isBrowsablePaper } from './paper-capability.js'

// capabilityColumns are the capability table's columns: the capability, its
// state, which shows from 16rem, and its detail, which sheds first.
const capabilityColumns: TableColumn<DeviceCapability>[] = [
  {
    key: 'capability',
    label: 'Capability',
    text: (capability) => capability.label || capability.id || '',
  },
  {
    key: 'state',
    label: 'State',
    minWidth: 5.5,
    grow: true,
    text: (capability) => formatCapabilityState(capability.state),
  },
  {
    key: 'detail',
    label: 'Detail',
    minWidth: 8,
    grow: true,
    text: (capability) => capability.detail ?? '',
  },
]

// DeviceCapabilityTable lists a device's declared capabilities under a
// section row with their count, as a table that stops at 30rem so a row
// reads from its name to its state across a wide pane. Opening rows calls
// onOpenCapability with the first opened capability, and the caller opens
// what that capability's kind serves. Rows the caller cannot open only select.
export function DeviceCapabilityTable({
  capabilities,
  onOpenCapability,
  onBrowse,
}: {
  capabilities: DeviceCapability[]
  onOpenCapability?: (capability: DeviceCapability) => void
  onBrowse?: (capability: DeviceCapability) => void
}) {
  // Keep the table's selection and sort with the viewer.
  const state = useListState(null, 'deviceCapabilities', {
    sortKey: 'capability',
    sortDirection: 'asc',
  })

  // Each capability is a row keyed by its stable id.
  const rows = useMemo<ListItem<DeviceCapability>[]>(
    () =>
      capabilities.map((capability, index) => ({
        id: capability.id || String(index),
        data: capability,
      })),
    [capabilities],
  )

  // Keep the table cells stable while capability states change.
  const columns = useMemo(() => browseColumns(onBrowse), [onBrowse])

  // Opening rows hands the first opened capability to the caller.
  const handleOpen = useCallback(
    (opened: ListItem<DeviceCapability>[]) => {
      const capability = opened.find((row) => row.data)?.data
      if (capability) onOpenCapability?.(capability)
    },
    [onOpenCapability],
  )

  // The section heading takes the table header's 14px inset, so its label
  // starts on the same edge as the Capability header below it, and draws as
  // every viewer's section headings: an icon, the label, then the count.
  return (
    <>
      <ViewerSectionHeading
        icon={<LuBlocks className="text-foreground-alt" />}
        count={capabilities.length}
        ruled={false}
        inset="table"
      >
        Capabilities
      </ViewerSectionHeading>
      <Table
        rows={rows}
        columns={columns}
        state={state}
        onOpen={handleOpen}
        label="Capabilities"
        className="min-h-0 max-w-120 flex-1"
        placeholder={
          <span className="text-xs">
            This Device has not offered any capabilities yet.
          </span>
        }
      />
    </>
  )
}

/**
 * browseColumns adds the Browse press to the name of a readable checkout root
 * and of the printers and scanners.
 */
function browseColumns(
  onBrowse?: (capability: DeviceCapability) => void,
): TableColumn<DeviceCapability>[] {
  const [first, ...rest] = capabilityColumns
  return [
    {
      ...first,
      cell: (capability: DeviceCapability) => (
        <>
          <span
            className="min-w-0 flex-1 truncate"
            title={first.text(capability)}
          >
            {first.text(capability)}
          </span>
          {onBrowse && isBrowsable(capability) && (
            <button
              type="button"
              className="focus-ring h-viewer-press w-viewer-press hover:bg-foreground/5 @pane-md:w-auto flex shrink-0 items-center justify-center gap-1 rounded px-1 text-xs pointer-coarse:min-h-11 pointer-coarse:min-w-11"
              aria-label={`Browse ${capability.checkoutRoot?.name || capability.label || 'folder'}`}
              title="Browse"
              onClick={(event) => {
                event.stopPropagation()
                onBrowse(capability)
              }}
            >
              {isBrowsablePaper(capability) ? (
                <LuPrinter aria-hidden className="size-3.5" />
              ) : (
                <LuFolderOpen aria-hidden className="size-3.5" />
              )}
              <span aria-hidden className="@pane-md:inline hidden">
                Browse
              </span>
            </button>
          )}
        </>
      ),
    },
    ...rest,
  ]
}

/** isBrowsable reports whether Browse opens the capability. */
function isBrowsable(capability: DeviceCapability): boolean {
  return isBrowsableCheckoutRoot(capability) || isBrowsablePaper(capability)
}

// formatCapabilityState names a capability state in the owner's words: an
// offered capability is not yet usable, Off is the Device's own setting, Not
// allowed here is this Space's access, and Failed carries its reason in the
// Detail column.
function formatCapabilityState(state?: DeviceCapabilityState): string {
  switch (state) {
    case DeviceCapabilityState.DECLARED:
      return 'Not ready yet'
    case DeviceCapabilityState.DISABLED:
      return 'Off'
    case DeviceCapabilityState.GRANT_BLOCKED:
      return 'Not allowed here'
    case DeviceCapabilityState.AVAILABLE:
      return 'Ready'
    case DeviceCapabilityState.ACTIVE:
      return 'In use'
    case DeviceCapabilityState.REJECTED:
      return 'Failed'
    default:
      return 'Not reported'
  }
}
