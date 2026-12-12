import type { Resource } from '@aptre/bldr-sdk/hooks/useResource.js'
import type { IWorldState } from '@s4wave/sdk/world/world-state.js'

import { useParams } from '@s4wave/web/router/router-context.js'
import type { ObjectViewerComponent } from '@s4wave/web/object/object.js'
import {
  ObjectViewerDetails,
  type ObjectViewerDetailsProps,
} from '@s4wave/web/object/ObjectViewerDetails.js'

const noop = () => {}

// world never arrives, so each lens shows its waiting state when selected
// and the Overview draws with the lens tabs as it does in a Space.
const world: Resource<IWorldState> = {
  value: null,
  loading: true,
  error: null,
  retry: noop,
}

// viewers are the two viewers a rewrite object offers.
const viewers: ObjectViewerComponent[] = [
  {
    componentID: 'glados.rewrite.viewer',
    typeID: 'glados/rewrite',
    name: 'Rewrite Workbench',
    component: () => null,
  },
  {
    componentID: 'spacewave.debug.viewer',
    typeID: '*',
    name: 'Debug Viewer',
    component: () => null,
  },
]

// longViewer has a name and component ID too long for a narrow pane.
const longViewer: ObjectViewerComponent = {
  ...viewers[0],
  name: 'Rewrite Workbench with side-by-side diff and annotations',
  componentID: 'glados.rewrite.workbench.side-by-side.viewer',
}

// base is a writable person's Overview of a rewrite object.
const base: ObjectViewerDetailsProps = {
  objectKey: 'glados/rewrites/isojs',
  typeID: 'glados/rewrite',
  rootRef: 'bafkreihdwdcefgh4dqkjv67uzcmw7ojee6xedzdetojuzjevtenxquvyku',
  exportUrl: '/exports/isojs.zip',
  availableComponents: viewers,
  selectedComponent: viewers[0],
  onComponentSelect: noop,
  onCloseClick: noop,
  onDeleteConfirm: () => new Promise<void>(noop),
  world,
  canWrite: true,
}

// fixtures are the Overview states the sweep opens, by the route's state
// segment.
const fixtures: Record<string, ObjectViewerDetailsProps> = {
  // writable may delete the object.
  writable: base,
  // read-only may not write the Space, so Delete hides.
  'read-only': { ...base, onDeleteConfirm: undefined, canWrite: false },
  // missing asked for a viewer this build does not have.
  missing: { ...base, missingComponentID: 'glados.rewrite.viewer.v2' },
  // one offers a single viewer and no export.
  one: {
    ...base,
    exportUrl: undefined,
    rootRef: undefined,
    availableComponents: viewers.slice(1),
    selectedComponent: viewers[1],
  },
  // long holds a long key and viewer name.
  long: {
    ...base,
    objectKey:
      'spaces/home/objects/notes/2026/quarterly-planning-and-retrospective',
    availableComponents: [longViewer, viewers[1]],
    selectedComponent: longViewer,
  },
  // bare has no World, so the Overview draws without lens tabs.
  bare: { ...base, world: undefined },
}

// ObjectInspectorDebug draws the Object Inspector's Overview in one state:
// /debug/ui/object-inspector/:state with writable, read-only, missing, one,
// long or bare.
export function ObjectInspectorDebug() {
  const params = useParams()
  const props = fixtures[params.state ?? ''] ?? base
  return (
    <div data-testid="object-inspector-debug" className="h-full w-full">
      <ObjectViewerDetails {...props} />
    </div>
  )
}
