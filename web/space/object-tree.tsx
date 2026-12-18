import React from 'react'
import {
  LuActivity,
  LuBookOpen,
  LuBox,
  LuBot,
  LuBrainCircuit,
  LuChartLine,
  LuCheck,
  LuClipboardList,
  LuDatabase,
  LuFile,
  LuFileQuestion,
  LuFileText,
  LuFolder,
  LuGitBranch,
  LuGauge,
  LuLayoutGrid,
  LuListChecks,
  LuListFilter,
  LuMessageSquareText,
  LuNetwork,
  LuPaintbrush,
  LuScale,
  LuTable,
  LuWrench,
} from 'react-icons/lu'

import type { TreeNode } from '@s4wave/web/ui/tree/TreeNode.js'
import type { IWorldState } from '@s4wave/sdk/world/world-state.js'
import type { ObjectMetadata } from '@s4wave/sdk/world/world.pb.js'
import {
  ObjectTypeVisibility,
  type ObjectTypeMetadata,
  type ObjectTypeRegistration,
} from '@s4wave/sdk/objecttype/registry/registry.pb.js'

// ObjectTreeNode holds metadata for a node in the object tree.
export interface ObjectTreeNode {
  objectKey: string
  objectType: string
  objectTypeLabel?: string
  objectTypeDescription?: string
  // isVirtual marks a node that is not an object: a key group, or a type.
  isVirtual: boolean
}

export interface SpaceObjectActionTarget {
  objectKey: string
  objectType: string
  label: string
  objectTypeLabel: string
  objectTypeDescription: string
}

// SpaceObjectTargets is a bounded listing of a Space's visible objects.
export interface SpaceObjectTargets {
  // targets are the first visible objects in key order.
  targets: SpaceObjectActionTarget[]
  // more is set when the Space has visible objects past targets.
  more: boolean
}

export type ObjectTypeMetadataById = ReadonlyMap<string, ObjectTypeMetadata>

// InternalTypes is the set of World types declared internal: bookkeeping a
// person did not make, such as Space settings, which browsers and pickers hide.
export type InternalTypes = ReadonlySet<string>

// listInternalTypes reads which of the World's present types are internal. The
// read touches one count entry per type, not the objects.
export async function listInternalTypes(
  world: IWorldState,
  signal?: AbortSignal,
): Promise<InternalTypes> {
  const counts = await world.listTypeCounts(signal)
  return new Set(
    counts.flatMap((entry) => (entry.internal ? [entry.typeId ?? ''] : [])),
  )
}

// isInternalObject returns whether an object of objectType is hidden from
// browsers and pickers: its World type is internal, or its registered viewer
// metadata marks it hidden or internal.
export function isInternalObject(
  objectType: string | undefined,
  internalTypes?: InternalTypes,
  metadataById?: ObjectTypeMetadataById,
): boolean {
  const typeId = objectType ?? ''
  return (
    !!internalTypes?.has(typeId) ||
    isHiddenObjectTypeMetadata(metadataById?.get(typeId))
  )
}

const iconSize = 'h-3.5 w-3.5'

const metadataIcons: Record<
  string,
  React.ComponentType<{ className?: string }>
> = {
  activity: LuActivity,
  'book-open': LuBookOpen,
  bot: LuBot,
  'brain-circuit': LuBrainCircuit,
  'chart-line': LuChartLine,
  check: LuCheck,
  'clipboard-list': LuClipboardList,
  file: LuFile,
  'file-question': LuFileQuestion,
  'file-text': LuFileText,
  gauge: LuGauge,
  'git-branch': LuGitBranch,
  'layout-grid': LuLayoutGrid,
  'list-checks': LuListChecks,
  'list-filter': LuListFilter,
  'message-square-text': LuMessageSquareText,
  network: LuNetwork,
  paintbrush: LuPaintbrush,
  scale: LuScale,
  table: LuTable,
  wrench: LuWrench,
}

export function buildObjectTypeMetadataMap(
  registrations: readonly ObjectTypeRegistration[],
): ObjectTypeMetadataById {
  const map = new Map<string, ObjectTypeMetadata>()
  const sorted = [...registrations].toSorted(
    (a, b) => (a.registrationId ?? 0) - (b.registrationId ?? 0),
  )
  for (const registration of sorted) {
    const typeId = registration.typeId ?? ''
    if (!typeId || !registration.metadata || map.has(typeId)) continue
    map.set(typeId, registration.metadata)
  }
  return map
}

// getObjectTypeIconComponent returns the icon component for an ObjectType.
export function getObjectTypeIconComponent(
  typeId: string,
  metadataById?: ObjectTypeMetadataById,
  fallback: React.ComponentType<{ className?: string }> = LuBox,
): React.ComponentType<{ className?: string }> {
  const iconName = metadataById?.get(typeId)?.iconName?.trim()
  if (iconName) return metadataIcons[iconName] ?? fallback

  switch (typeId) {
    case 'alpha/object-layout':
      return LuLayoutGrid
    case 'unixfs/fs-node':
      return LuFile
    case 'git/repo':
    case 'git/worktree':
      return LuGitBranch
    case 'canvas':
      return LuPaintbrush
    case 'kv/store':
    case 'sql/db':
      return LuDatabase
    case 'sql/query':
      return LuFileText
    case 'sql/schema':
    case 'sql/query-result':
      return LuTable
    case 'sql/table-view':
      return LuListFilter
    case 'sql/workbench':
      return LuLayoutGrid
    default:
      return fallback
  }
}

// getObjectTypeIcon returns the icon element for a given object type ID.
export function getObjectTypeIcon(
  typeId: string,
  metadataById?: ObjectTypeMetadataById,
): React.ReactNode {
  const Icon = getObjectTypeIconComponent(typeId, metadataById)
  return <Icon className={iconSize} />
}

// getObjectTypeLabel returns a human-readable label for a given object type ID.
export function getObjectTypeLabel(
  typeId: string,
  metadataById?: ObjectTypeMetadataById,
): string {
  const displayName = metadataById?.get(typeId)?.displayName?.trim()
  if (displayName) return displayName

  switch (typeId) {
    case 'alpha/object-layout':
      return 'Layout'
    case 'unixfs/fs-node':
      return 'File System'
    case 'git/repo':
      return 'Git Repository'
    case 'git/worktree':
      return 'Git Worktree'
    case 'canvas':
      return 'Canvas'
    case 'kv/store':
      return 'Key/Value Store'
    case 'sql/db':
      return 'SQL Database'
    case 'sql/query':
      return 'SQL Query'
    case 'sql/query-result':
      return 'SQL Query Result'
    case 'sql/schema':
      return 'SQL Schema'
    case 'sql/table-view':
      return 'SQL Table View'
    case 'sql/workbench':
      return 'SQL Workbench'
    default:
      return typeId || 'Object'
  }
}

export function getObjectTypeDescription(
  typeId: string,
  metadataById?: ObjectTypeMetadataById,
): string {
  return metadataById?.get(typeId)?.description?.trim() ?? ''
}

export function getObjectDisplayName(objectKey: string): string {
  const key = objectKey.trim()
  switch (key) {
    case 'object-layout':
      return 'Layout'
    case 'unixfs':
      return 'Files'
    case 'canvas':
      return 'Canvas'
    case 'notes':
      return 'Notes'
    case 'chat':
      return 'Chat'
  }

  const segment = key.split('/').filter(Boolean).at(-1) ?? key
  return humanizeObjectKeySegment(segment)
}

// keyName names an object from its key when its type declares no title: the
// key's last segment, skipping trailing segments that only repeat the type,
// so "sessions/01jd8/llm-session" of type "glados/llm-session" reads "01jd8"
// rather than the type's name on every row. A role segment the type's name
// ends with, or that ends with the type's name, also repeats the type, so
// "sessions/01jd8/transcript" of type "glados/llm-transcript" reads "01jd8".
// A bare number names nothing on its own, so it reads with its owner and
// role: "tasks/build/pass/1" of type "forge/pass" reads "build pass 1".
export function keyName(objectKey: string, typeId: string): string {
  const parts = objectKey.split('/').filter(Boolean)
  const kind = typeId.split('/').at(-1) ?? ''
  while (parts.length > 1 && repeatsKind(parts.at(-1) ?? '', kind)) parts.pop()
  const last = parts.at(-1) ?? ''
  if (parts.length > 1 && /^\d+$/.test(last)) {
    parts.pop()
    const role = repeatsKind(parts.at(-1) ?? '', kind) ? parts.pop() : ''
    const owner = parts.length ? getObjectDisplayName(parts.join('/')) : ''
    return [owner, role, last].filter(Boolean).join(' ')
  }
  return getObjectDisplayName(parts.join('/'))
}

// repeatsKind reports whether a key segment only repeats a type's kind, the
// last segment of its ID.
function repeatsKind(segment: string, kind: string): boolean {
  return (
    !!kind &&
    (segment === kind ||
      kind.endsWith('-' + segment) ||
      segment.endsWith('-' + kind))
  )
}

// getObjectLabel names a listed object: the title its type declares, else
// its key's name. Listings read declarations to name objects apart, such as
// the Briefs of different sessions that share the key segment "brief".
export function getObjectLabel(object: ObjectMetadata): string {
  return (
    object.declaration?.title?.trim() ||
    keyName(object.objectKey ?? '', object.typeId ?? '')
  )
}

// isObjectKeyName reports whether name is one the interface derives from
// objectKey alone: the key, its last segment, or its display name.
export function isObjectKeyName(name: string, objectKey: string): boolean {
  const segment = objectKey.split('/').filter(Boolean).at(-1) ?? objectKey
  return (
    name === objectKey ||
    name === segment ||
    name === getObjectDisplayName(objectKey)
  )
}

// buildSpaceObjectActionTargets builds the action targets of the listed
// objects that are not internal, in key order.
export function buildSpaceObjectActionTargets(
  objects: readonly ObjectMetadata[],
  metadataById?: ObjectTypeMetadataById,
  internalTypes?: InternalTypes,
): SpaceObjectActionTarget[] {
  return objects
    .flatMap((object) => {
      if (isInternalObject(object.typeId, internalTypes, metadataById)) {
        return []
      }
      const objectKey = object.objectKey ?? ''
      const objectType = object.typeId ?? ''
      return [
        {
          objectKey,
          objectType,
          label: getObjectLabel(object),
          objectTypeLabel: getObjectTypeLabel(objectType, metadataById),
          objectTypeDescription: getObjectTypeDescription(
            objectType,
            metadataById,
          ),
        },
      ]
    })
    .toSorted((a, b) => a.objectKey.localeCompare(b.objectKey))
}

// spaceObjectTargetLimit bounds how many objects an action menu lists.
const spaceObjectTargetLimit = 100

// spaceObjectTargetPages bounds how many pages a target listing reads to skip
// hidden objects.
const spaceObjectTargetPages = 5

// listSpaceObjectTargets lists the first visible objects of a World.
export async function listSpaceObjectTargets(
  world: IWorldState,
  metadataById?: ObjectTypeMetadataById,
  signal?: AbortSignal,
): Promise<SpaceObjectTargets> {
  const internalTypes = await listInternalTypes(world, signal)
  const targets: SpaceObjectActionTarget[] = []
  let startAfter = ''
  for (let page = 0; page < spaceObjectTargetPages; page++) {
    const { objects = [], more } = await world.listObjects(
      { startAfter, limit: spaceObjectTargetLimit + 1, declared: true },
      signal,
    )
    targets.push(
      ...buildSpaceObjectActionTargets(objects, metadataById, internalTypes),
    )
    if (targets.length > spaceObjectTargetLimit) {
      return { targets: targets.slice(0, spaceObjectTargetLimit), more: true }
    }

    startAfter = objects.at(-1)?.objectKey ?? ''
    if (!more || !startAfter) return { targets, more: false }
  }
  return { targets, more: true }
}

function humanizeObjectKeySegment(segment: string): string {
  const decoded = safeDecodeURIComponent(segment)
  if (decoded === segment && !/[-_\s%]/.test(segment)) return segment
  const words = decoded.replace(/[-_]+/g, ' ').replace(/\s+/g, ' ').trim()
  if (!words) return segment || 'Object'
  return words.replace(/\b\w/g, (char) => char.toUpperCase())
}

function safeDecodeURIComponent(value: string): string {
  try {
    return decodeURIComponent(value)
  } catch {
    return value
  }
}

function isHiddenObjectTypeMetadata(
  metadata: ObjectTypeMetadata | undefined,
): boolean {
  return (
    metadata?.visibility === ObjectTypeVisibility.HIDDEN ||
    metadata?.visibility === ObjectTypeVisibility.INTERNAL
  )
}

// OBJECT_KEY_DELIMITER separates the levels of the object tree.
export const OBJECT_KEY_DELIMITER = '/'

// ObjectLevel is one listed level of the object tree: its nodes in key order
// and whether entries after them were left unread.
export interface ObjectLevel {
  nodes: TreeNode<ObjectTreeNode>[]
  more: boolean
}

// objectLevelPrefix returns the key prefix listed under a tree node. The root
// level is the empty prefix.
export function objectLevelPrefix(nodeID: string): string {
  return nodeID ? nodeID + OBJECT_KEY_DELIMITER : ''
}

// openKeyParents lists the key tree's nodes whose levels a person can see:
// the root, and each expanded node whose ancestors are all expanded. A
// collapsed subtree keeps its expansion without being read.
export function openKeyParents(expandedIds: ReadonlySet<string>): string[] {
  const open = (id: string): boolean => {
    const cut = id.lastIndexOf(OBJECT_KEY_DELIMITER)
    return (
      cut < 0 || (expandedIds.has(id.slice(0, cut)) && open(id.slice(0, cut)))
    )
  }
  return ['', ...Array.from(expandedIds).filter(open).toSorted()]
}

// listObjectLevel reads at most limit entries directly under prefix and builds
// their tree nodes. Deeper keys arrive grouped, so the read stays bounded by
// limit however many objects lie below.
export async function listObjectLevel(
  world: IWorldState,
  prefix: string,
  limit: number,
  metadataById?: ObjectTypeMetadataById,
  signal?: AbortSignal,
): Promise<ObjectLevel> {
  const internalTypes = await listInternalTypes(world, signal)
  const objects: ObjectMetadata[] = []
  const groups: string[] = []
  let startAfter = ''
  let more = true
  while (more && objects.length + groups.length < limit) {
    const page = await world.listObjects(
      {
        prefix,
        delimiter: OBJECT_KEY_DELIMITER,
        startAfter,
        declared: true,
        limit: limit - objects.length - groups.length,
      },
      signal,
    )
    objects.push(...(page.objects ?? []))
    groups.push(...(page.prefixes ?? []))
    more = !!page.more

    // The next page starts after the page's greatest entry.
    const lastObject = page.objects?.at(-1)?.objectKey ?? ''
    const lastGroup = page.prefixes?.at(-1) ?? ''
    const last = lastObject > lastGroup ? lastObject : lastGroup
    if (!last) break
    startAfter = last
  }
  return {
    nodes: buildObjectLevel(objects, groups, metadataById, internalTypes),
    more,
  }
}

// buildObjectLevel builds the tree nodes of one level from its listed objects
// and key groups. An object and the group of keys below it share one node.
export function buildObjectLevel(
  objects: readonly ObjectMetadata[],
  groups: readonly string[],
  metadataById?: ObjectTypeMetadataById,
  internalTypes?: InternalTypes,
): TreeNode<ObjectTreeNode>[] {
  const entries = new Map<
    string,
    { object?: SpaceObjectActionTarget; hasChildren: boolean }
  >()
  for (const object of buildSpaceObjectActionTargets(
    objects,
    metadataById,
    internalTypes,
  )) {
    entries.set(object.objectKey, { object, hasChildren: false })
  }
  for (const group of groups) {
    const id = group.slice(0, -OBJECT_KEY_DELIMITER.length)
    if (!id) continue
    const entry = entries.get(id)
    if (entry) {
      entry.hasChildren = true
    } else {
      entries.set(id, { hasChildren: true })
    }
  }

  return Array.from(entries.entries())
    .toSorted((a, b) => a[0].localeCompare(b[0]))
    .map(([id, { object, hasChildren }]) => {
      const node: TreeNode<ObjectTreeNode> = object
        ? {
            id,
            name: object.label,
            detail: object.objectTypeLabel,
            icon: getObjectTypeIcon(object.objectType, metadataById),
            data: {
              objectKey: id,
              objectType: object.objectType,
              objectTypeLabel: object.objectTypeLabel,
              objectTypeDescription: object.objectTypeDescription,
              isVirtual: false,
            },
          }
        : {
            id,
            name: humanizeObjectKeySegment(
              id.split(OBJECT_KEY_DELIMITER).at(-1) ?? id,
            ),
            detail: '',
            icon: <LuFolder className={iconSize} />,
            data: {
              objectKey: id,
              objectType: '',
              objectTypeLabel: '',
              objectTypeDescription: '',
              isVirtual: true,
            },
          }
      if (hasChildren) node.hasChildren = true
      return node
    })
}
