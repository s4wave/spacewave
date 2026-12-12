import { LuFolder } from 'react-icons/lu'

import type { Resource } from '@aptre/bldr-sdk/hooks/useResource.js'

import {
  initialBrowserState,
  type BrowserScreen,
  type BrowserState,
} from '@s4wave/app/space/browser/object-browser.js'
import { ObjectBrowserView } from '@s4wave/app/space/browser/ObjectBrowserView.js'
import type { ObjectWrites } from '@s4wave/app/space/browser/ObjectActionsMenu.js'
import {
  objectRowNode,
  typeNodeId,
  type BrowserData,
} from '@s4wave/app/space/browser/useBrowserRead.js'
import type { ObjectTypeMetadata } from '@s4wave/sdk/objecttype/registry/registry.pb.js'
import { keyToIRI } from '@s4wave/sdk/world/graph-utils.js'
import type {
  ObjectDeclaration,
  ObjectMetadata,
} from '@s4wave/sdk/world/world.pb.js'
import {
  ObjectRelationsPanel,
  type ObjectRelations,
  type RelationsView,
} from '@s4wave/web/object/relations/ObjectRelations.js'
import {
  groupRelations,
  nameTypeWith,
} from '@s4wave/web/object/relations/relations.js'
import { useParams } from '@s4wave/web/router/router-context.js'
import {
  getObjectTypeIcon,
  type ObjectTreeNode,
} from '@s4wave/web/space/object-tree.js'
import type {
  LevelActions,
  TreeLevel,
  TreeLevels,
} from '@s4wave/web/space/tree-levels.js'
import type { TreeNode } from '@s4wave/web/ui/tree/TreeNode.js'
import { useTreeState } from '@s4wave/web/ui/tree/TreeState.js'

// noop stands in for every press the fixtures do not follow.
const noop = () => {}

// nameType names the fixture types as their registrations do. The fixture
// has no type registry, so it carries the names GLaDOS registers here.
const nameType = nameTypeWith(
  new Map<string, ObjectTypeMetadata>(
    Object.entries({
      'glados/llm-session': 'LLM session',
      'glados/goal': 'Goal',
      'glados/agent': 'Agent',
      'glados/llm-usage-event': 'Inference receipt',
      'spacewave/device': 'Device',
      'forge/job': 'Forge job',
    }).map(([typeId, displayName]) => [typeId, { displayName }]),
  ),
)

// noopWrites stand in for the row actions, which the fixtures do not follow.
const noopWrites: ObjectWrites = {
  openViewer: noop,
  setIndex: async () => {},
  rename: async () => {},
  remove: async () => {},
  newObject: noop,
  canDelete: true,
  indexPath: 'goals/dock',
}

// noopLevels stand in for the levels' Show more and Retry.
const noopLevels: LevelActions = { more: noop, retry: noop }

// treeState is the browser on its first screen, the tree by type.
const treeState: BrowserState = initialBrowserState

// keyState is the browser on the tree by key.
const keyState: BrowserState = { ...initialBrowserState, grouping: 'keys' }

// sessionKey is the LLM session of the mock-up's example.
const sessionKey = 'sessions/01JD8/llm-session'

// sessionObject is the mock-up's session example as the host reads it: the
// objects, relations and declarations GLaDOS declares for its session, Goal,
// Agent and receipts (title, state, time and tokens), a Forge job's state as
// the host declares it, and an untitled Device. It goes through the same
// grouping as a live read, and shows in the object details' relations.
function sessionObject(): ObjectRelations {
  const ago = (h: number) => new Date(Date.now() - h * 3600_000)
  const objects: [
    key: string,
    typeId: string,
    declaration: ObjectDeclaration | undefined,
    link?: [predicate: string, direction: 'out' | 'in'],
  ][] = [
    [
      sessionKey,
      'glados/llm-session',
      { title: 'Fix replay stall on thumper', state: 'active', time: ago(2) },
    ],
    [
      'goals/replay-stall',
      'glados/goal',
      { title: 'Replay waits at an operation it cannot read', state: 'open' },
      ['<glados/llm-session/goal>', 'out'],
    ],
    [
      'agents/boss',
      'glados/agent',
      { title: 'Boss', time: ago(300) },
      ['<glados/llm-session/agent>', 'out'],
    ],
    [
      'devices/thumper',
      'spacewave/device',
      { title: 'thumper', time: ago(9000) },
      ['<glados/runs-on>', 'out'],
    ],
    [
      'jobs/build-glados-thumper',
      'forge/job',
      { state: 'running', time: ago(1) },
      ['<glados/agent-turn-job-session>', 'in'],
    ],
    [
      'sessions/01JD9/llm-session',
      'glados/llm-session',
      { title: 'World regeneration rehearsal', state: 'closed', time: ago(5) },
      ['<glados/llm-session/parent>', 'in'],
    ],
    ...Array.from({ length: 42 }, (_, i): (typeof objects)[number] => [
      'usage/' + String(i + 1).padStart(2, '0'),
      'glados/llm-usage-event',
      {
        title: 'claude-opus-5-5',
        time: ago(2 - i / 30),
        measures: [{ name: 'tokens', value: i < 38 ? 45_000 : 47_500 }],
      },
      ['<glados/llm-usage-event/session>', 'in'],
    ]),
  ]
  const metadata = new Map<string, ObjectMetadata>(
    objects.map(([objectKey, typeId, declaration]) => [
      objectKey,
      { objectKey, typeId, declaration },
    ]),
  )
  const self = keyToIRI(sessionKey)
  const quads = objects.flatMap(([key, , , link]) =>
    link ? [{ key, predicate: link[0], direction: link[1] }] : [],
  )
  const bucket = {
    outgoing: quads
      .filter((q) => q.direction === 'out')
      .map((q) => ({
        subject: self,
        predicate: q.predicate,
        obj: keyToIRI(q.key),
      })),
    incoming: quads
      .filter((q) => q.direction === 'in')
      .map((q) => ({
        subject: keyToIRI(q.key),
        predicate: q.predicate,
        obj: self,
      })),
  }
  return {
    objectKey: sessionKey,
    typeId: 'glados/llm-session',
    title: metadata.get(sessionKey)?.declaration?.title ?? '',
    groups: groupRelations(bucket, metadata),
    truncated: false,
  }
}

// BrowserFixture is one state of ObjectBrowser.tla drawn with fixed data.
interface BrowserFixture {
  title: string
  state: BrowserState
  screen: BrowserScreen
  data: BrowserData | null
  error?: string
  // expanded are the tree's open rows.
  expanded?: string[]
}

// RelationsFixture is an object's relations as the object details draw them.
interface RelationsFixture {
  title: string
  relations: Resource<ObjectRelations>
  view: RelationsView
  offline?: boolean
}

// Fixture is one drawn state: of the browser, or of an object's relations.
type Fixture = BrowserFixture | RelationsFixture

// readyRelations is a finished read of an object's relations.
const readyRelations = (value: ObjectRelations): Resource<ObjectRelations> => ({
  value,
  loading: false,
  error: null,
  retry: noop,
})

// screenOf is a ready, online screen of a view.
const screenOf = (
  view: BrowserScreen['view'],
  over: Partial<BrowserScreen> = {},
): BrowserScreen => ({
  view,
  load: 'ready',
  conn: 'up',
  count: 29_786,
  ...over,
})

// typeCounts are a GLaDOS Space's types and counts, as the operator's Space
// holds them.
const typeCounts = [
  { typeId: 'glados/llm-usage-event', count: 29_240 },
  { typeId: 'glados/goal', count: 273 },
  { typeId: 'glados/llm-session', count: 196 },
  { typeId: 'glados/agent', count: 14 },
  { typeId: 'forge/job', count: 58 },
  { typeId: 'spacewave/device', count: 3 },
  { typeId: 'glados/code-landings', count: 2 },
]

// untitledSessions are sessions of a GLaDOS plugin that declares no titles:
// the list names each by the key segment that tells them apart.
const untitledSessions = [
  '07301kmmh18t8sp8y04nv5h82e',
  '07301kmkz3q5bd1vx2e1f0w6aa',
  '07301kmjr2c0d0yy0pc4w9a8hm',
  '07301kmh7b2xg1p6n5ew3r0c1t',
].map((id) => ({
  objectKey: 'glados/sessions/' + id + '/llm-session',
  typeId: 'glados/llm-session',
  title: '',
  state: '',
}))

// sessionRows are an open type's first page: titled sessions, then sessions
// of a plugin that declares no titles, named by the key segment that tells
// them apart.
const sessionRows: TreeNode<ObjectTreeNode>[] = [
  {
    objectKey: sessionKey,
    typeId: 'glados/llm-session',
    title: 'Fix replay stall on thumper',
    state: 'active',
  },
  {
    objectKey: 'sessions/01JD9/llm-session',
    typeId: 'glados/llm-session',
    title: 'World regeneration rehearsal',
    state: 'closed',
  },
  ...untitledSessions,
].map(objectRowNode)

// typeTree is the tree by type with the given levels read.
function typeTree(levels: [string, TreeLevel<ObjectTreeNode>][]): BrowserData {
  return {
    view: 'tree',
    tree: { grouping: 'types', types: typeCounts, levels: new Map(levels) },
  }
}

// keyGroup is a key group's row in the tree by key.
function keyGroup(key: string, name: string): TreeNode<ObjectTreeNode> {
  return {
    id: key,
    name,
    icon: <LuFolder className="size-3.5" />,
    hasChildren: true,
    data: { objectKey: key, objectType: '', isVirtual: true },
  }
}

// keyObject is an object's row in the tree by key.
function keyObject(
  key: string,
  name: string,
  typeId: string,
): TreeNode<ObjectTreeNode> {
  return {
    id: key,
    name,
    detail: nameType(typeId),
    icon: getObjectTypeIcon(typeId),
    data: { objectKey: key, objectType: typeId, isVirtual: false },
  }
}

// keyLevels are the tree by key with its root and goals/ read.
const keyLevels: TreeLevels<ObjectTreeNode> = new Map([
  [
    '',
    {
      state: 'ready',
      more: false,
      nodes: [
        keyGroup('agents', 'Agents'),
        keyGroup('devices', 'Devices'),
        keyGroup('goals', 'Goals'),
        keyGroup('sessions', 'Sessions'),
        keyObject('settings', 'Settings', 'spacewave/space-settings'),
      ],
    },
  ],
  [
    'goals',
    {
      state: 'ready',
      more: false,
      nodes: [
        keyObject('goals/dock', 'Dock the world browser', 'glados/goal'),
        keyObject(
          'goals/replay-stall',
          'Replay waits at an operation it cannot read',
          'glados/goal',
        ),
      ],
    },
  ],
])

// fixtures are the states of ObjectBrowser.tla: the tree by type with a type
// open, reading and failed, the tree by key, search results, offline, a
// failed read, a read in flight, and a Space with no objects. The session
// example draws an object's relations as the object details show them, with
// the GLaDOS declarations no scenario Space can hold without the GLaDOS
// plugin.
const fixtures: Record<string, Fixture> = {
  types: {
    title: 'Objects by type',
    state: treeState,
    screen: screenOf('tree'),
    data: typeTree([]),
  },
  'type-open': {
    title: 'A type open, with more to show',
    state: treeState,
    screen: screenOf('tree'),
    data: typeTree([
      [
        typeNodeId('glados/llm-session'),
        { state: 'ready', nodes: sessionRows, more: true },
      ],
    ]),
    expanded: [typeNodeId('glados/llm-session')],
  },
  'type-levels': {
    title: 'A type reading, and one that failed',
    state: treeState,
    screen: screenOf('tree'),
    data: typeTree([
      [
        typeNodeId('glados/goal'),
        { state: 'failed', error: 'world: transaction discarded' },
      ],
    ]),
    expanded: [typeNodeId('glados/agent'), typeNodeId('glados/goal')],
  },
  keys: {
    title: 'Objects by key',
    state: keyState,
    screen: screenOf('tree'),
    data: { view: 'tree', tree: { grouping: 'keys', levels: keyLevels } },
    expanded: ['goals'],
  },
  search: {
    title: 'Search results',
    state: {
      ...initialBrowserState,
      nav: { view: 'search', query: 'replay' },
    },
    screen: screenOf('search'),
    data: {
      view: 'search',
      groups: [
        {
          typeId: 'glados/goal',
          rows: [
            {
              objectKey: 'goals/replay-stall',
              typeId: 'glados/goal',
              title: 'Replay waits at an operation it cannot read',
              state: 'open',
            },
          ],
        },
        {
          typeId: 'glados/llm-session',
          rows: [
            {
              objectKey: sessionKey,
              typeId: 'glados/llm-session',
              title: 'Fix replay stall on thumper',
              state: 'active',
            },
          ],
        },
      ],
    },
  },
  'search-loading': {
    title: 'Search while results load',
    state: {
      ...initialBrowserState,
      nav: { view: 'search', query: 'replay' },
    },
    screen: screenOf('search', { load: 'loading' }),
    data: null,
  },
  'tree-offline': {
    title: 'Offline: reconnecting',
    state: treeState,
    screen: screenOf('tree', { conn: 'down' }),
    data: typeTree([]),
  },
  offline: {
    title: 'Cannot load: offline',
    state: treeState,
    screen: screenOf('tree', { load: 'failed', conn: 'down' }),
    data: null,
    error: 'connection to the Space closed',
  },
  failed: {
    title: 'Cannot load: the read failed',
    state: treeState,
    screen: screenOf('tree', { load: 'failed' }),
    data: null,
    error: 'world: transaction discarded',
  },
  loading: {
    title: 'Loading',
    state: treeState,
    screen: screenOf('tree', { load: 'loading' }),
    data: null,
  },
  empty: {
    title: 'No objects',
    state: treeState,
    screen: screenOf('tree', { count: 0 }),
    data: typeTree([]),
  },
  session: {
    title: 'Session example: relations graph',
    relations: readyRelations(sessionObject()),
    view: 'graph',
  },
  'session-list': {
    title: 'Session example: relations list',
    relations: readyRelations(sessionObject()),
    view: 'list',
  },
  'session-offline': {
    title: 'Session example: relations offline',
    relations: readyRelations(sessionObject()),
    view: 'graph',
    offline: true,
  },
  'relations-empty': {
    title: 'An object with no relations',
    relations: readyRelations({
      objectKey: 'goals/dock',
      typeId: 'glados/goal',
      title: 'Dock the world browser',
      groups: [],
      truncated: false,
    }),
    view: 'graph',
  },
}

/**
 * ObjectBrowserStatesDebug draws the object browser in one state named by
 * the route, filling the page as a viewer pane does, or every state in
 * 720x500 frames when none is named.
 */
export function ObjectBrowserStatesDebug() {
  const { state } = useParams()
  if (state && fixtures[state]) {
    return (
      <div className="bg-background-primary flex h-full w-full flex-col">
        <FixtureView key={state} name={state} fixture={fixtures[state]} />
      </div>
    )
  }
  return (
    <div className="flex flex-col gap-6 overflow-auto p-4">
      {Object.entries(fixtures).map(([name, fixture]) => (
        <section
          key={name}
          aria-label={fixture.title}
          className="border-foreground/10 bg-background-primary flex h-125 w-180 shrink-0 flex-col rounded-md border"
        >
          <FixtureView name={name} fixture={fixture} />
        </section>
      ))}
    </div>
  )
}

// FixtureView draws one fixture: an object's relations in a details column,
// or the browser.
function FixtureView({ name, fixture }: { name: string; fixture: Fixture }) {
  if ('relations' in fixture) {
    return (
      <div className="flex-1 overflow-auto px-4 py-3">
        <div className="mx-auto w-full max-w-2xl">
          <ObjectRelationsPanel
            relations={fixture.relations}
            offline={!!fixture.offline}
            nameType={nameType}
            onOpenObject={noop}
            initialView={fixture.view}
          />
        </div>
      </div>
    )
  }
  return <BrowserFixtureView name={name} fixture={fixture} />
}

// BrowserFixtureView draws one fixture's browser, its tree open as the
// fixture says.
function BrowserFixtureView({
  name,
  fixture,
}: {
  name: string
  fixture: BrowserFixture
}) {
  const expandedIds = new Set(fixture.expanded)
  const types = useTreeState(null, 'fixture-types-' + name, { expandedIds })
  const keys = useTreeState(null, 'fixture-keys-' + name, { expandedIds })
  return (
    <ObjectBrowserView
      state={fixture.state}
      screen={fixture.screen}
      data={fixture.data}
      error={fixture.error}
      nameType={nameType}
      typeIcon={(typeId) => getObjectTypeIcon(typeId)}
      trees={{ types, keys }}
      levelActions={noopLevels}
      writes={noopWrites}
      onEvent={noop}
      onRetry={noop}
      onAdd={noop}
    />
  )
}
