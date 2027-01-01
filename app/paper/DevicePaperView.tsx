import { useMemo } from 'react'
import { LuArrowLeft, LuExternalLink, LuPrinter } from 'react-icons/lu'

import type { Identity } from '@go/github.com/s4wave/spacewave/paper/paper.pb.js'
import { ViewerBar } from '@s4wave/web/object/ViewerBar.js'
import {
  ViewerStatus,
  type ViewerStatusProps,
} from '@s4wave/web/object/ViewerStatus.js'
import { type ListItem, useListState } from '@s4wave/web/ui/list/index.js'
import {
  StatusChip,
  Table,
  type TableColumn,
} from '@s4wave/web/ui/table/Table.js'

import { type MachineKind, machineKinds } from './machine-action.js'
import { describePaperState, type PaperStatus } from './paper-path.js'

/** FoundMachine is a printer or scanner on a Device's network. */
export interface FoundMachine {
  kind: MachineKind
  identity: Identity
  status: PaperStatus
}

/** DevicePaperViewProps are the machines one Device finds. */
export interface DevicePaperViewProps {
  // device is the Device's name.
  device: string
  // status takes the table's place while the Device cannot answer.
  status: ViewerStatusProps | null
  machines: FoundMachine[]
  // searching is set until the Device searched for both kinds.
  searching: boolean
  onOpen: (machine: FoundMachine) => void
  back: () => void
}

/**
 * DevicePaperView lists the printers and scanners on a Device's network. Open
 * adds one to the Space, or shows it when the Space has it.
 */
export function DevicePaperView({
  device,
  status,
  machines,
  searching,
  onOpen,
  back,
}: DevicePaperViewProps) {
  // Name a machine by its kind too, since one body often is both.
  const state = useListState(null, 'devicePaper', {
    sortKey: 'name',
    sortDirection: 'asc',
  })
  const rows = useMemo<ListItem<FoundMachine>[]>(
    () =>
      machines.map((machine) => ({
        id: `${machine.kind}/${machine.identity.id}`,
        data: machine,
      })),
    [machines],
  )
  const columns = useMemo(() => machineColumns(onOpen), [onOpen])
  return (
    <div className="bg-background-primary flex h-full min-h-0 flex-col overflow-hidden">
      <ViewerBar
        icon={<LuPrinter />}
        title="Printers and scanners"
        description={device}
        actions={[
          {
            id: 'device',
            label: 'Back to Device',
            icon: <LuArrowLeft />,
            onClick: back,
          },
        ]}
      />
      {status ? (
        <ViewerStatus {...status} />
      ) : (
        <Table
          rows={rows}
          columns={columns}
          state={state}
          onOpen={(opened) => {
            const machine = opened.find((row) => row.data)?.data
            if (machine) onOpen(machine)
          }}
          label="Printers and scanners"
          className="max-w-viewer-table min-h-0 flex-1"
          placeholder={
            <span className="text-xs">
              {searching ? 'Searching' : 'No printer or scanner answered.'}
            </span>
          }
        />
      )}
    </div>
  )
}

/** machineColumns are the machine, what it is, its state and its model. */
function machineColumns(
  onOpen: (machine: FoundMachine) => void,
): TableColumn<FoundMachine>[] {
  const name = ({ kind, identity }: FoundMachine) =>
    identity.name || identity.makeAndModel || machineKinds[kind].name
  return [
    {
      key: 'name',
      label: 'Name',
      text: name,
      cell: (machine) => (
        <>
          <span className="min-w-0 flex-1 truncate" title={name(machine)}>
            {name(machine)}
          </span>
          <button
            type="button"
            className="focus-ring h-viewer-press w-viewer-press hover:bg-foreground/5 @pane-md:w-auto flex shrink-0 items-center justify-center gap-1 rounded px-1 text-xs pointer-coarse:min-h-11 pointer-coarse:min-w-11"
            aria-label={`Open ${name(machine)}, ${machineKinds[machine.kind].name}`}
            title="Open"
            onClick={(event) => {
              event.stopPropagation()
              onOpen(machine)
            }}
          >
            <LuExternalLink aria-hidden className="size-3.5" />
            <span aria-hidden className="@pane-md:inline hidden">
              Open
            </span>
          </button>
        </>
      ),
    },
    {
      key: 'kind',
      label: 'Kind',
      minWidth: 4.5,
      text: ({ kind }) => machineKinds[kind].name,
    },
    {
      key: 'state',
      label: 'State',
      minWidth: 8,
      text: ({ status }) => describePaperState(status.state).label,
      cell: ({ status }) => {
        const { label, tone } = describePaperState(status.state)
        return <StatusChip tone={tone}>{label}</StatusChip>
      },
    },
    {
      key: 'model',
      label: 'Model',
      minWidth: 9,
      grow: true,
      text: ({ identity, status }) =>
        status.detail || identity.makeAndModel || '',
    },
  ]
}
