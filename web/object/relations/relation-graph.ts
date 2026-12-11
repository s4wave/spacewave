import {
  measureSummary,
  objectName,
  stateSummary,
  type NameType,
  type RelationGroup,
} from './relations.js'

// The relations graph's layout: the open object in the middle row, what it
// points to in the row above and what points to it in the row below. Each
// node carries its relation's name inside it, so no label floats beside an
// edge, and the rows fit the pane's width: a narrower pane holds fewer nodes
// per row and folds the rest into one node that opens the list.
//
// Expanding a related object draws its own relations one row further out:
// past the outgoing row for an object above the center, past the incoming row
// for one below it. An object shows once; a relation to an object already
// drawn joins the two with a cross edge. The graph draws at most
// graphNodeCap nodes and reports when it left some out.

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
  // lineGap is the space between the wrapped lines of one hop's row.
  lineGap: 20,
  // perParent bounds the nodes one expanded object adds, the last of them
  // counting the rest.
  perParent: 8,
} as const

// graphNodeCap bounds the nodes the graph draws, the open object included.
export const graphNodeCap = 100

// GraphNode is one box of the graph: the open object, a related object, a
// family of related objects of one type, or the relations past what a row
// holds.
export interface GraphNode {
  id: string
  kind: 'center' | 'object' | 'family' | 'more'
  // direction is the relation's direction from the object it hangs from:
  // out when that object points to the node, in when the node points to it.
  direction?: 'out' | 'in'
  // side is the half of the graph the node sits in: out above the center,
  // in below it.
  side?: 'out' | 'in'
  // hop is the node's distance from the open object, 0 for the center.
  hop: number
  // parentKey is the object the node's relation hangs from.
  parentKey?: string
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

// GraphEdge is one drawn relation line.
export interface GraphEdge {
  id: string
  // d is the SVG path, ending at the arrow's head.
  d: string
  // cross marks a relation between two objects the tree already drew
  // elsewhere.
  cross: boolean
}

// GraphLayout is the placed graph and its drawing size.
export interface GraphLayout {
  width: number
  height: number
  center: GraphNode
  related: GraphNode[]
  edges: GraphEdge[]
  // capped is set when graphNodeCap left nodes out.
  capped: boolean
}

// GraphSlot is one related node before placement: a group, or several
// single-object groups to the same object, merged so an object shows once.
interface GraphSlot {
  id: string
  groups: RelationGroup[]
}

// Draft is a node before placement.
type Draft = Omit<GraphNode, 'x' | 'y' | 'width' | 'height'>

// CrossLink is a relation from an expanded object to an object already drawn.
interface CrossLink {
  fromKey: string
  toKey: string
  direction: 'out' | 'in'
  predicate: string
}

// layoutRelationGraph places the open object, its relation groups and the
// relations of each expanded object in a drawing width pixels wide.
// expansions maps an expanded object's key to its relation groups.
export function layoutRelationGraph(
  center: { objectKey: string; typeId: string; title: string },
  groups: readonly RelationGroup[],
  nameType: NameType,
  width: number,
  expansions?: ReadonlyMap<string, readonly RelationGroup[]>,
  cap: number = graphNodeCap,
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

  // Take the hop-1 rows within the cap, noting each object drawn.
  const placed = new Set<string>([center.objectKey])
  let budget = Math.max(0, cap - 1)
  let capped = false
  const take = (drafts: Draft[]): Draft[] => {
    const kept = drafts.slice(0, budget)
    if (kept.length < drafts.length) capped = true
    budget -= kept.length
    for (const d of kept) if (d.objectKey) placed.add(d.objectKey)
    return kept
  }
  const hop1 = (side: 'out' | 'in') =>
    take(
      rowNodes(slotsOf(groups, side), side, columns, nameType).map((d) => ({
        ...d,
        side,
        hop: 1,
        parentKey: center.objectKey,
      })),
    )
  const lines: Record<'out' | 'in', Draft[][]> = { out: [], in: [] }
  const frontier: Record<'out' | 'in', Draft[]> = {
    out: hop1('out'),
    in: hop1('in'),
  }
  for (const side of ['out', 'in'] as const) {
    if (frontier[side].length) lines[side].push(frontier[side])
  }

  // Grow each side outward one hop at a time from the expanded objects.
  const crossLinks: CrossLink[] = []
  for (let hop = 2; expansions?.size; hop++) {
    let grew = false
    for (const side of ['out', 'in'] as const) {
      const next: Draft[] = []
      for (const parent of frontier[side]) {
        const parentKey = parent.objectKey
        const parentGroups = parentKey && expansions.get(parentKey)
        if (!parentKey || !parentGroups) continue
        const children = childDrafts(
          parent,
          parentGroups,
          placed,
          crossLinks,
          nameType,
        ).map((d) => ({ ...d, side, hop, parentKey }))
        next.push(...take(children))
      }
      frontier[side] = next.filter((d) => d.kind === 'object')
      if (next.length) {
        grew = true
        for (let i = 0; i < next.length; i += columns) {
          lines[side].push(next.slice(i, i + columns))
        }
      }
    }
    if (!grew) break
  }

  // Lay the lines from the top: the outermost outgoing line first, the
  // center, then the incoming lines outward.
  let y = 0
  const related: GraphNode[] = []
  const placeLine = (line: Draft[]) => {
    const rowWidth = line.length * nodeWidth + (line.length - 1) * m.gap
    const left = (width - rowWidth) / 2
    line.forEach((node, i) => {
      related.push({
        ...node,
        x: left + i * (nodeWidth + m.gap) + nodeWidth / 2,
        y: y + m.node / 2,
        width: nodeWidth,
        height: m.node,
      })
    })
    y += m.node
  }
  const gapBetween = (a: Draft[], b: Draft[]) =>
    a[0].hop === b[0].hop ? m.lineGap : m.rowGap
  for (let i = lines.out.length - 1; i >= 0; i--) {
    placeLine(lines.out[i])
    y += i > 0 ? gapBetween(lines.out[i], lines.out[i - 1]) : m.rowGap
  }
  const centerNode: GraphNode = {
    id: 'center',
    kind: 'center',
    hop: 0,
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
  lines.in.forEach((line, i) => {
    y += i > 0 ? gapBetween(lines.in[i - 1], line) : m.rowGap
    placeLine(line)
  })

  return {
    width,
    height: y,
    center: centerNode,
    related,
    edges: graphEdges(centerNode, related, crossLinks),
    capped,
  }
}

// childDrafts lists the nodes an expanded object adds: its relations to
// objects not yet drawn, up to perParent of them with the last counting the
// rest. A relation to an object already drawn, other than the center and the
// object the parent hangs from, becomes a cross link instead.
function childDrafts(
  parent: Draft,
  groups: readonly RelationGroup[],
  placed: Set<string>,
  crossLinks: CrossLink[],
  nameType: NameType,
): Omit<Draft, 'side' | 'hop' | 'parentKey'>[] {
  const parentKey = parent.objectKey ?? ''
  const drafts: Omit<Draft, 'side' | 'hop' | 'parentKey'>[] = []
  const counts: number[] = []
  for (const direction of ['out', 'in'] as const) {
    for (const slot of slotsOf(groups, direction)) {
      const [group] = slot.groups
      const single = group.members.length === 1 ? group.members[0] : undefined
      if (single && placed.has(single.objectKey)) {
        if (single.objectKey !== parent.parentKey) {
          for (const g of slot.groups) {
            crossLinks.push({
              fromKey: parentKey,
              toKey: single.objectKey,
              direction,
              predicate: g.predicate,
            })
          }
        }
        continue
      }
      const node = slotNode(slot, direction, nameType)
      drafts.push({ ...node, id: parentKey + ' ' + node.id })
      counts.push(group.members.length)
      if (single) placed.add(single.objectKey)
    }
  }
  const limit = graphMetrics.perParent
  if (drafts.length <= limit) return drafts

  // Fold the rest into one node that opens the list.
  const shown = drafts.slice(0, limit - 1)
  const count = counts.slice(limit - 1).reduce((sum, n) => sum + n, 0)
  for (const d of drafts.slice(limit - 1)) {
    if (d.kind === 'object' && d.objectKey) placed.delete(d.objectKey)
  }
  shown.push({
    id: parentKey + ' more',
    kind: 'more',
    direction: 'out',
    relation: '',
    title: count + ' more',
    detail: 'Show in list',
  })
  return shown
}

// graphEdges routes the drawn relations: each related node to the object it
// hangs from, and each cross link between two drawn objects, once.
function graphEdges(
  center: GraphNode,
  related: readonly GraphNode[],
  crossLinks: readonly CrossLink[],
): GraphEdge[] {
  const byKey = new Map<string, GraphNode>([[center.objectKey ?? '', center]])
  for (const node of related) {
    if (node.kind === 'object' && node.objectKey) {
      byKey.set(node.objectKey, byKey.get(node.objectKey) ?? node)
    }
  }
  const edges: GraphEdge[] = []
  for (const node of related) {
    if (node.hop <= 1) {
      edges.push({ id: node.id, d: edgePath(center, node), cross: false })
      continue
    }
    const parent = byKey.get(node.parentKey ?? '')
    if (!parent) continue
    edges.push({ id: node.id, d: treePath(parent, node), cross: false })
  }
  const seen = new Set<string>()
  for (const link of crossLinks) {
    const from = byKey.get(link.fromKey)
    const to = byKey.get(link.toKey)
    if (!from || !to || to === center || from === to) continue
    const [a, b] = link.direction === 'out' ? [from, to] : [to, from]
    const id = 'cross ' + a.id + ' ' + link.predicate + ' ' + b.id
    if (seen.has(id)) continue
    seen.add(id)
    edges.push({ id, d: crossPath(a, b), cross: true })
  }
  return edges
}

// edgePath routes the edge between the center and a hop-1 node through the
// bus halfway between their rows, pointing from the object that holds the
// relation to the one it reaches.
export function edgePath(center: GraphNode, node: GraphNode): string {
  const above = node.side === 'out'
  const nodeEnd = node.y + (above ? 1 : -1) * (node.height / 2)
  const centerEnd = center.y + (above ? -1 : 1) * (center.height / 2)
  const bus = (nodeEnd + centerEnd) / 2
  const path = (x0: number, y0: number, x1: number, y1: number) =>
    `M${x0} ${y0} V${bus} H${x1} V${y1}`
  return node.direction === 'out'
    ? path(center.x, centerEnd, node.x, nodeEnd)
    : path(node.x, nodeEnd, center.x, centerEnd)
}

// treePath curves from an expanded object to a node it added, further out on
// the same side, pointing along the relation.
function treePath(parent: GraphNode, node: GraphNode): string {
  const above = node.side === 'out'
  const parentEnd = parent.y + (above ? -1 : 1) * (parent.height / 2)
  const nodeEnd = node.y + (above ? 1 : -1) * (node.height / 2)
  return node.direction === 'in'
    ? curve(node.x, nodeEnd, parent.x, parentEnd)
    : curve(parent.x, parentEnd, node.x, nodeEnd)
}

// crossPath curves between two drawn objects, from a to b, leaving each by
// the side that faces the other; two nodes of one line arc over it.
function crossPath(a: GraphNode, b: GraphNode): string {
  if (a.y === b.y) {
    const top = a.y - a.height / 2
    const lift = top - graphMetrics.lineGap
    return `M${a.x} ${top} C${a.x} ${lift} ${b.x} ${lift} ${b.x} ${top}`
  }
  const down = b.y > a.y
  return curve(
    a.x,
    a.y + (down ? 1 : -1) * (a.height / 2),
    b.x,
    b.y + (down ? -1 : 1) * (b.height / 2),
  )
}

// curve is a vertical S-curve from (x0, y0) to (x1, y1).
function curve(x0: number, y0: number, x1: number, y1: number): string {
  const mid = (y0 + y1) / 2
  return `M${x0} ${y0} C${x0} ${mid} ${x1} ${mid} ${x1} ${y1}`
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
): Omit<Draft, 'hop'>[] {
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
): Omit<Draft, 'hop'> {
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
