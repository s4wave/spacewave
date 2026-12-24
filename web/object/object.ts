import type { IObjectState } from '@s4wave/sdk/world/object-state.js'
import type { IWorldState } from '@s4wave/sdk/world/world-state.js'
import type { Resource } from '@aptre/bldr-sdk/hooks/useResource.js'
import type { ObjectInfo } from './object.pb.js'
import type { SpaceContents } from '@s4wave/sdk/space/contents.js'
import { FSNodeTypeID } from '@go/github.com/s4wave/spacewave/db/unixfs/block/fstree_typeid.pb.js'
import type { ViewerProvenance } from './viewer-sandbox-policy.js'

// ObjectViewerComponentProps are the props passed to object viewer components.
export interface ObjectViewerComponentProps {
  // objectInfo contains metadata about the object being viewed.
  objectInfo: ObjectInfo
  // worldState is the world state resource.
  worldState: Resource<IWorldState>
  // objectState is the world object state, undefined for standalone unixfs.
  objectState?: IObjectState
  // spaceContents is the mounted Space contents resource when this viewer is
  // rendered from a Space route. External plugin bundles cannot rely on
  // app-bundle React contexts being shared, so process-capable viewers receive
  // the resource through the viewer contract.
  spaceContents?: Resource<SpaceContents>
}

// getObjectKey extracts the objectKey from an ObjectInfo.
export function getObjectKey(info: ObjectInfo): string {
  if (info?.info?.case === 'worldObjectInfo') {
    return info.info.value.objectKey ?? ''
  }
  if (info?.info?.case === 'unixfsObjectInfo') {
    return info.info.value.unixfsId ?? ''
  }
  return ''
}

// getTypeID extracts the typeID from an ObjectInfo.
export function getTypeID(info: ObjectInfo): string {
  if (info?.info?.case === 'worldObjectInfo') {
    return info.info.value.objectType ?? ''
  }
  return FSNodeTypeID
}

// ObjectViewerComponent describes a registered viewer component.
export interface ObjectViewerComponent {
  // componentID is the stable identifier used for persisted viewer selection.
  componentID: string
  // typeID is the type identifier this component handles.
  typeID: string
  // name is the display name of the component.
  name: string
  // category is the grouping category for the component selector dropdown.
  category?: string
  // defaultForType opens this component for its type when the person has
  // chosen none. Without a default component, the first component of the
  // type opens.
  defaultForType?: boolean
  // disablePadding removes the default 5px viewer content padding.
  disablePadding?: boolean
  // requiresObjectState indicates whether the component needs the generic
  // world object handle before it can render. Components that open their typed
  // resource directly can render from a trusted object type hint.
  requiresObjectState?: boolean
  // provenance records the trust tier and approval state for
  // ViewerSandboxPolicy. An app's catalog names the builtin tier on each of
  // its own viewers and the viewer registry names the tier of a plugin's viewer. A
  // viewer without provenance is untrusted.
  provenance?: ViewerProvenance
  // scriptUrl is the bundle URL used when mounting inside SandboxedViewerFrame.
  scriptUrl?: string
  // component is the React component to render.
  component: React.ComponentType<ObjectViewerComponentProps>
}
