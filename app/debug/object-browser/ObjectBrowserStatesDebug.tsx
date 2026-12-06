import {
  groupRelations,
  initialBrowserState,
  nameTypeWith,
  type BrowserScreen,
  type BrowserState,
} from '@s4wave/app/space/browser/object-browser.js'
import { ObjectBrowserView } from '@s4wave/app/space/browser/ObjectBrowserView.js'
import type { BrowserData } from '@s4wave/app/space/browser/useBrowserRead.js'
import type { ObjectTypeMetadata } from '@s4wave/sdk/objecttype/registry/registry.pb.js'
import { keyToIRI } from '@s4wave/sdk/world/graph-utils.js'
import type {
  ObjectDeclaration,
  ObjectMetadata,
} from '@s4wave/sdk/world/world.pb.js'
import { useParams } from '@s4wave/web/router/router.js'

// noop stands in for every press the fixtures do not follow.
const noop = () => {}

// typesState is the browser on its first screen.
const typesState: BrowserState = initialBrowserState

// objectState is the browser on an object opened from a type's list.
const objectState: BrowserState = {
  nav: {
    view: 'object',
    objectKey: 'goals/dock',
    list: { view: 'objects', typeId: 'glados/goal' },
  },
  rel: 'graph',
}

// sessionKey is the LLM session of the mock-up's example.
const sessionKey = 'sessions/01JD8/llm-session'

// sessionState is the browser on the session, opened from the sessions list.
const sessionState = (rel: BrowserState['rel']): BrowserState => ({
  nav: {
    view: 'object',
    objectKey: sessionKey,
    list: { view: 'objects', typeId: 'glados/llm-session' },
  },
  rel,
})

// sessionScreen is the session's screen with every read done.
const sessionScreen: BrowserScreen = {
  view: 'object',
  load: 'ready',
  conn: 'up',
  target: 'present',
  count: 49,
}

// sessionObject is the mock-up's session example as the host reads it: the
// objects, relations and declarations GLaDOS declares for its session, Goal,
// Agent and receipts (title, state, time and tokens), a Forge job's state as
// the host declares it, and an untitled Device. It goes through the same
// grouping as a live read.
function sessionObject(): BrowserData {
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
  const declared = metadata.get(sessionKey)?.declaration
  return {
    view: 'object',
    object: {
      objectKey: sessionKey,
      typeId: 'glados/llm-session',
      title: declared?.title ?? '',
      state: declared?.state ?? '',
      time: declared?.time,
      groups: groupRelations(bucket, metadata),
      truncated: false,
    },
  }
}

// Fixture is one state of ObjectBrowser.tla drawn with fixed data.
interface Fixture {
  title: string
  state: BrowserState
  screen: BrowserScreen
  data: BrowserData | null
  error?: string
}

// screenOf is a ready, online screen of a view.
const screenOf = (
  view: BrowserScreen['view'],
  over: Partial<BrowserScreen> = {},
): BrowserScreen => ({
  view,
  load: 'ready',
  conn: 'up',
  target: 'present',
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

// fixtures are the states of ObjectBrowser.tla: the types, a type's objects,
// search results, an object as a graph and as a list, deleted by another
// writer, offline, a failed read, a read in flight, and a Space with no
// objects. The session example carries the GLaDOS declarations no scenario
// Space can hold without the GLaDOS plugin.
const fixtures: Record<string, Fixture> = {
  types: {
    title: 'Types and their counts',
    state: typesState,
    screen: screenOf('types'),
    data: { view: 'types', types: typeCounts },
  },
  objects: {
    title: 'A type without declared titles',
    state: {
      nav: { view: 'objects', typeId: 'glados/llm-session' },
      rel: 'graph',
    },
    screen: screenOf('objects'),
    data: { view: 'objects', rows: untitledSessions, more: true, count: 196 },
  },
  search: {
    title: 'Search results',
    state: { nav: { view: 'search', query: 'replay' }, rel: 'graph' },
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
    state: { nav: { view: 'search', query: 'replay' }, rel: 'graph' },
    screen: screenOf('search', { load: 'loading' }),
    data: null,
  },
  session: {
    title: 'Session example',
    state: sessionState('graph'),
    screen: sessionScreen,
    data: sessionObject(),
  },
  'session-list': {
    title: 'Session example, list',
    state: sessionState('list'),
    screen: sessionScreen,
    data: sessionObject(),
  },
  'session-offline': {
    title: 'Session example, offline',
    state: sessionState('graph'),
    screen: { ...sessionScreen, conn: 'down' },
    data: sessionObject(),
  },
  deleted: {
    title: 'Deleted by another writer',
    state: objectState,
    screen: screenOf('object', { target: 'deleted' }),
    data: { view: 'object', object: null },
  },
  offline: {
    title: 'Cannot load: offline',
    state: objectState,
    screen: screenOf('object', { load: 'failed', conn: 'down' }),
    data: null,
    error: 'connection to the Space closed',
  },
  failed: {
    title: 'Cannot load: the read failed',
    state: typesState,
    screen: screenOf('types', { load: 'failed' }),
    data: null,
    error: 'world: transaction discarded',
  },
  loading: {
    title: 'Loading',
    state: typesState,
    screen: screenOf('types', { load: 'loading' }),
    data: null,
  },
  empty: {
    title: 'No objects',
    state: typesState,
    screen: screenOf('types', { count: 0 }),
    data: { view: 'types', types: [] },
  },
}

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
        <FixtureView fixture={fixtures[state]} />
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
          <FixtureView fixture={fixture} />
        </section>
      ))}
    </div>
  )
}

// FixtureView draws one fixture's browser.
function FixtureView({ fixture }: { fixture: Fixture }) {
  return (
    <ObjectBrowserView
      state={fixture.state}
      screen={fixture.screen}
      data={fixture.data}
      error={fixture.error}
      nameType={nameType}
      onEvent={noop}
      onRetry={noop}
      onOpen={noop}
      onMore={noop}
      onAdd={noop}
      keys={null}
    />
  )
}
