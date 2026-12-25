import {
  AccountRow,
  type AccountRowState,
} from '@s4wave/app/session/AccountRow.js'
import type {
  DisplayNameEditor,
  DisplayNameEditState,
} from '@s4wave/app/session/DisplayNameEditor.js'
import { SpaceRootCard } from '@s4wave/app/session/SessionSelector.js'
import {
  SpaceRootRuntimeStatus,
  SpaceRootStatus,
  type SpaceRootAliasRecord,
  type WatchSpaceRootRuntimeResponse,
} from '@s4wave/sdk/root/root.pb.js'
import { LauncherGroup, LauncherPanel } from '@s4wave/web/ui/launcher.js'

// AccountRowFixture is one state of the session picker's account row.
interface AccountRowFixture {
  label: string
  row: AccountRowState
  title: string
  subtitle: string
  changed?: boolean
}

const unnamedTitle = 'Local account'
const unnamedSubtitle = 'Local · created Nov 4, 2026, 3:12 PM'

// fixtures lists every row state AccountRow.tla reaches.
const fixtures: AccountRowFixture[] = [
  {
    label: 'Loading',
    row: { kind: 'loading' },
    title: 'Account 1',
    subtitle: 'Local',
  },
  {
    label: 'Cloud account',
    row: { kind: 'named', renamable: false, pin: false },
    title: 'alice',
    subtitle: 'Cloud',
  },
  {
    label: 'Inactive cloud account',
    row: { kind: 'named', renamable: false, pin: false },
    title: 'bob',
    subtitle: 'Cloud · inactive',
  },
  {
    label: 'Linked local account',
    row: { kind: 'named', renamable: true, pin: false },
    title: 'Travel laptop',
    subtitle: 'Local · linked to cloud',
  },
  {
    label: 'Named, opens with a PIN',
    row: { kind: 'named', renamable: false, pin: true },
    title: 'Family',
    subtitle: 'Local',
  },
  {
    label: 'Named',
    row: { kind: 'named', renamable: true, pin: false },
    title: 'Work laptop',
    subtitle: 'Local',
  },
  {
    label: 'Unnamed local account',
    row: { kind: 'unnamed' },
    title: unnamedTitle,
    subtitle: unnamedSubtitle,
  },
  {
    label: 'Locked: named after unlocking',
    row: { kind: 'locked' },
    title: 'Local account',
    subtitle: 'Local · created Oct 30, 2026, 9:41 AM',
  },
  {
    label: 'Editing the name',
    row: { kind: 'editing', draft: 'Home desktop' },
    title: unnamedTitle,
    subtitle: unnamedSubtitle,
    changed: true,
  },
  {
    label: 'Saving',
    row: { kind: 'saving', draft: 'Home desktop' },
    title: unnamedTitle,
    subtitle: unnamedSubtitle,
    changed: true,
  },
  {
    label: 'Save failed',
    row: {
      kind: 'failed',
      draft: 'Home desktop',
      error: 'The account is not ready',
    },
    title: unnamedTitle,
    subtitle: unnamedSubtitle,
    changed: true,
  },
]

// rootFixtures lists the state root rows the picker draws: open with its
// accounts, starting, and unavailable.
const rootFixtures: {
  label: string
  record: SpaceRootAliasRecord
  open: boolean
  runtime?: WatchSpaceRootRuntimeResponse
}[] = [
  {
    label: 'State root, open',
    record: {
      aliasId: 'fixture-open',
      displayName: 'Archive drive',
      status: SpaceRootStatus.SpaceRootStatus_READY,
      native: { path: '/Volumes/Archive/.spacewave' },
    },
    open: true,
    runtime: {
      status: SpaceRootRuntimeStatus.SpaceRootRuntimeStatus_READY,
      runtimeSessions: [
        {
          session: { sessionIndex: 1 },
          metadata: { providerId: 'local', displayName: 'Old desktop' },
          spaces: [
            { spaceMeta: { name: 'Notes' } },
            { spaceMeta: { name: 'Photos' } },
          ],
        },
        {
          session: { sessionIndex: 2 },
          metadata: { providerId: 'local' },
          spaces: [],
        },
      ],
    },
  },
  {
    label: 'State root, starting',
    record: {
      aliasId: 'fixture-starting',
      displayName: 'Backup',
      status: SpaceRootStatus.SpaceRootStatus_READY,
      native: { path: '/Users/me/backup/.spacewave' },
    },
    open: true,
    runtime: {
      status: SpaceRootRuntimeStatus.SpaceRootRuntimeStatus_STARTING,
    },
  },
  {
    label: 'State root, closed',
    record: {
      aliasId: 'fixture-closed',
      displayName: 'Laptop copy',
      status: SpaceRootStatus.SpaceRootStatus_READY,
      native: { path: '/Users/me/laptop/.spacewave' },
    },
    open: false,
  },
  {
    label: 'State root, missing',
    record: {
      aliasId: 'fixture-missing',
      displayName: 'USB stick',
      status: SpaceRootStatus.SpaceRootStatus_MISSING,
      statusMessage: 'The directory is not mounted',
    },
    open: false,
  },
]

// fixtureEditor is a display name editor frozen in one state.
function fixtureEditor(row: AccountRowState, changed: boolean) {
  const state: DisplayNameEditState =
    row.kind === 'editing' || row.kind === 'saving' || row.kind === 'failed'
      ? row
      : { kind: 'viewing' }
  const noop = () => {}
  const editor: DisplayNameEditor = {
    state,
    changed,
    start: noop,
    edit: noop,
    cancel: noop,
    save: noop,
  }
  return editor
}

// AccountRowsDebug renders the session picker's account row in each state,
// inside the launcher panel the picker draws.
export function AccountRowsDebug() {
  return (
    <main className="bg-background-landing flex h-full w-full justify-center overflow-auto px-4 py-12">
      <LauncherPanel className="h-fit w-full max-w-xl" prompt="Account rows">
        {fixtures.map((fixture) => (
          <LauncherGroup key={fixture.label} heading={fixture.label}>
            <AccountRow
              row={fixture.row}
              sessionIndex={0}
              title={fixture.title}
              subtitle={fixture.subtitle}
              editor={fixtureEditor(fixture.row, !!fixture.changed)}
              onSelect={() => {}}
            />
          </LauncherGroup>
        ))}
        {rootFixtures.map((fixture) => (
          <LauncherGroup key={fixture.label} heading={fixture.label}>
            <SpaceRootCard
              record={fixture.record}
              open={fixture.open}
              runtime={fixture.runtime}
              onOpenChange={() => {}}
            />
          </LauncherGroup>
        ))}
      </LauncherPanel>
    </main>
  )
}
