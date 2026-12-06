import {
  measureSummary,
  objectName,
  stateSummary,
  type NameType,
  type RelationGroup,
} from './object-browser.js'

// The relations graph's layout: the open object in the middle row, what it
// points to in the row above and what points to it in the row below. Each
// node carries its relation's name inside it, so no label floats beside an
// edge, and the rows fit the pane's width: a narrower pane holds fewer nodes
// per row and folds the rest into one node that opens the list.

// graphMetrics are the graph's sizes in CSS pixels.
export const graphMetrics = {
  // node is the height of a related node: relation, title and detail lines.
  node: 58,
  // center is the height of the open object's node.
  center: 48,
  // minNode and maxNode bound a related node's width.
  minNode: 148,
  maxNode: 208,
  // maxCenter bounds the open object's node width.
  maxCenter: 288,
  // gap is the space between nodes of a row.
  gap: 12,
  // rowGap is the space between rows, which holds the edges' bus.
  rowGap: 40,
  // maxColumns bounds the nodes of a row on the widest pane.
  maxColumns: 5,
} as const

// GraphNode is one box of the graph: the open object, a related object, a
// family of related objects of one type, or the relations past what a row
// holds.
export interface GraphNode {
  id: string
  kind: 'center' | 'object' | 'family' | 'more'
  direction?: 'out' | 'in'
  x: number
  y: number
  width: number
  height: number
  // relation names the relations the node stands for, empty on the center
  // and on a more node.
  relation: string
  title: string
  detail: string
  // objectKey is the object a center or object node stands for.
  objectKey?: string
}

// GraphLayout is the placed graph and its drawing size.
export interface GraphLayout {
  width: number
  height: number
  center: GraphNode
  related: GraphNode[]
}

// GraphSlot is one related node before placement: a group, or several
// single-object groups to the same object, merged so an object shows once.
interface GraphSlot {
  id: string
  groups: RelationGroup[]
}

// layoutRelationGraph places the open object and its relation groups in a
// drawing width pixels wide.
export function layoutRelationGraph(
  center: { objectKey: string; typeId: string; title: string },
  groups: readonly RelationGroup[],
  nameType: NameType,
  width: number,
): GraphLayout {
  const m = graphMetrics
  const columns = Math.max(
    1,
    Math.min(m.maxColumns, Math.floor((width + m.gap) / (m.minNode + m.gap))),
  )
  const nodeWidth = Math.min(
    m.maxNode,
    (width - (columns - 1) * m.gap) / columns,
  )
  const out = slotsOf(groups, 'out')
  const into = slotsOf(groups, 'in')

  // Lay the rows from the top: outgoing, the center, incoming.
  let y = 0
  const related: GraphNode[] = []
  const placeRow = (slots: GraphSlot[], direction: 'out' | 'in') => {
    const nodes = rowNodes(slots, direction, columns, nameType)
    const rowWidth = nodes.length * nodeWidth + (nodes.length - 1) * m.gap
    const left = (width - rowWidth) / 2
    nodes.forEach((node, i) => {
      related.push({
        ...node,
        x: left + i * (nodeWidth + m.gap) + nodeWidth / 2,
        y: y + m.node / 2,
        width: nodeWidth,
        height: m.node,
      })
    })
    y += m.node + m.rowGap
  }
  if (out.length) placeRow(out, 'out')
  const centerNode: GraphNode = {
    id: 'center',
    kind: 'center',
    x: width / 2,
    y: y + m.center / 2,
    width: Math.min(m.maxCenter, width),
    height: m.center,
    relation: '',
    title: objectName(center),
    detail: nameType(center.typeId),
    objectKey: center.objectKey,
  }
  y += m.center
  if (into.length) {
    y += m.rowGap
    placeRow(into, 'in')
    y -= m.rowGap
  }

  return { width, height: y, center: centerNode, related }
}

// slotsOf lists one direction's groups as slots, merging the single-object
// groups that reach the same object under several relations.
function slotsOf(
  groups: readonly RelationGroup[],
  direction: 'out' | 'in',
): GraphSlot[] {
  const slots: GraphSlot[] = []
  const byObject = new Map<string, GraphSlot>()
  for (const group of groups) {
    if (group.direction !== direction) continue
    const single = group.members.length === 1 ? group.members[0] : undefined
    const merged = single && byObject.get(single.objectKey)
    if (merged) {
      merged.groups.push(group)
      continue
    }
    const slot = { id: group.id, groups: [group] }
    if (single) byObject.set(single.objectKey, slot)
    slots.push(slot)
  }
  return slots
}

// rowNodes turns a row's slots into unplaced nodes: up to columns of them,
// the last one counting the rest when they do not fit.
function rowNodes(
  slots: GraphSlot[],
  direction: 'out' | 'in',
  columns: number,
  nameType: NameType,
): Omit<GraphNode, 'x' | 'y' | 'width' | 'height'>[] {
  const fits = slots.length <= columns
  const shown = fits ? slots : slots.slice(0, columns - 1)
  const nodes = shown.map((slot) => slotNode(slot, direction, nameType))
  if (fits) return nodes

  const rest = slots.slice(shown.length)
  const count = rest.reduce(
    (sum, slot) => sum + slot.groups[0].members.length,
    0,
  )
  nodes.push({
    id: direction + ' more',
    kind: 'more',
    direction,
    relation: '',
    title: count + ' more',
    detail: 'Show in list',
  })
  return nodes
}

// slotNode is a slot's node: one object with its type, or a family with its
// count, its members' states and their summed measures.
function slotNode(
  slot: GraphSlot,
  direction: 'out' | 'in',
  nameType: NameType,
): Omit<GraphNode, 'x' | 'y' | 'width' | 'height'> {
  const [group] = slot.groups
  const relation = slot.groups.map((g) => g.label).join(', ')
  if (group.members.length === 1) {
    const member = group.members[0]
    return {
      id: slot.id,
      kind: 'object',
      direction,
      relation,
      title: objectName(member),
      detail: [nameType(member.typeId), member.state]
        .filter(Boolean)
        .join(', '),
      objectKey: member.objectKey,
    }
  }
  return {
    id: slot.id,
    kind: 'family',
    direction,
    relation,
    title: group.members.length + ' ' + nameType(group.typeId, true),
    detail:
      [stateSummary(group.members), measureSummary(group.members)]
        .filter(Boolean)
        .join(', ') || 'Show in list',
  }
}
