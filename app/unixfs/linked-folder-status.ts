import { DeviceCapabilityState } from '@s4wave/sdk/device/device.pb.js'

import {
  type UploadHold,
  uploadHoldDetail,
  uploadHoldLabels,
} from '@s4wave/app/session/upload-hold.js'

// LinkedFolderNodeTypeID is the Flowgraph node type of a linked folder, Go's
// sdk/unixfs/linkedfolder NodeTypeID.
export const LinkedFolderNodeTypeID = 'unixfs/linked-folder'

// LinkedNode is the linked-folder node's state, as its Device's capability
// shows it: a full sync with the files and bytes linked so far, following
// the folder with the files that keep changing, or stopped because the
// folder's root is on another file system.
export type LinkedNode =
  | { kind: 'indexing'; files: number | null; bytes: number | null }
  | { kind: 'watching'; changing: number }
  | { kind: 'rejected' }

// indexingCounts matches the counts core/unixfs/linkedfolder IndexingDetail
// writes: "indexing; <files> files, <bytes> bytes".
const indexingCounts = /^indexing; (\d+) files, (\d+) bytes$/

// watchingChanging matches the files waiting out a backoff after "watching".
const watchingChanging = /^watching; (\d+) files? changing/

// parseLinkedNode reads the node's state from its capability. A node not yet
// running, or still starting, has begun the full sync that opens every link.
export function parseLinkedNode(
  state: DeviceCapabilityState | undefined,
  detail: string | undefined,
): LinkedNode {
  if (state === DeviceCapabilityState.REJECTED) return { kind: 'rejected' }
  const text = detail ?? ''
  if (state === DeviceCapabilityState.ACTIVE && text.startsWith('watching')) {
    const changing = watchingChanging.exec(text)
    return { kind: 'watching', changing: changing ? Number(changing[1]) : 0 }
  }
  const counts = indexingCounts.exec(text)
  return {
    kind: 'indexing',
    files: counts ? Number(counts[1]) : null,
    bytes: counts ? Number(counts[2]) : null,
  }
}

// SpacewaveCloudHolder names Spacewave Cloud among a file's holders.
const SpacewaveCloudHolder = 'Spacewave Cloud'

// LinkedFolderObservation is what one person observes of a linked folder.
export interface LinkedFolderObservation {
  // linker is set on the Device that links the folder.
  linker: boolean
  // online is whether the linking Device answers.
  online: boolean
  // node is the linked-folder node's state.
  node: LinkedNode
  // hold is why this session's cloud upload queue stopped. Only the linking
  // Device's session holds the folder's uploads.
  hold: UploadHold
  // deviceName names the linking Device.
  deviceName: string
  // cloud is set when the Space keeps a copy in Spacewave Cloud.
  cloud: boolean
}

// LinkedFolderNotice is the notice the Drive view draws for a linked folder.
export interface LinkedFolderNotice {
  // state identifies the drawn state for tests and screenshots.
  state:
    | 'linker-asleep'
    | 'linker-rejected'
    | 'linker-held'
    | 'linker-indexing'
    | 'linker-watching'
    | 'member-indexing'
    | 'member-newer'
    | 'member-available'
    | 'member-unavailable'
  tone: 'neutral' | 'warning' | 'alert' | 'brand'
  role: 'status' | 'alert'
  // text is the notice's words, the spec's Hint or RowHint.
  text: string
  // detail follows text: counts, what to do, or the holders.
  detail?: string
  // holders names who holds the files, on a member's notice.
  holders?: string[]
  // reset offers Reset, recording the folder's new file system.
  reset?: boolean
}

// linkedFolderNotice draws LinkedFolderStatus.tla's Hint for the linking
// Device and its RowHint for a member, from what each one observes. It
// returns null when a member has nothing to learn: the linking Device serves
// the published files.
export function linkedFolderNotice(
  o: LinkedFolderObservation,
): LinkedFolderNotice | null {
  return o.linker ? linkerNotice(o) : memberNotice(o)
}

// linkerNotice is Hint("linker"): asleep, then a rejected root needing Reset,
// then the upload hold, then indexing, else linked.
function linkerNotice(o: LinkedFolderObservation): LinkedFolderNotice {
  if (!o.online) {
    return {
      state: 'linker-asleep',
      tone: 'neutral',
      role: 'status',
      text: 'This Device continues indexing when it wakes',
    }
  }
  if (o.node.kind === 'rejected') {
    return {
      state: 'linker-rejected',
      tone: 'warning',
      role: 'alert',
      text: 'The folder is on another disk now',
      detail:
        'Reset the link and Spacewave indexes the folder where it is now. It removes files from the Drive that the folder no longer has.',
      reset: true,
    }
  }
  if (o.hold !== 'none') {
    return {
      state: 'linker-held',
      tone: 'alert',
      role: 'alert',
      text: uploadHoldLabels[o.hold],
      detail: uploadHoldDetail(o.hold),
    }
  }
  if (o.node.kind === 'indexing') {
    return {
      state: 'linker-indexing',
      tone: 'brand',
      role: 'status',
      text: 'Indexing the folder',
      detail: indexingDetail(o.node),
    }
  }
  return {
    state: 'linker-watching',
    tone: 'neutral',
    role: 'status',
    text: 'Linked',
    detail: o.node.changing
      ? `${countLabel(o.node.changing, 'file')} changing. Spacewave links them once they settle.`
      : undefined,
  }
}

// memberNotice is RowHint for a member, who observes the linking Device's
// state and which holders the Space has, never the owner's disk.
function memberNotice(o: LinkedFolderObservation): LinkedFolderNotice | null {
  const holders = [o.deviceName, ...(o.cloud ? [SpacewaveCloudHolder] : [])]
  const serving = o.online && o.node.kind !== 'rejected'
  if (serving && o.node.kind === 'indexing') {
    return {
      state: 'member-indexing',
      tone: 'neutral',
      role: 'status',
      text: "The owner's Device is indexing the folder",
      detail: indexingDetail(o.node),
    }
  }
  if (serving && o.node.kind === 'watching' && o.node.changing > 0) {
    return {
      state: 'member-newer',
      tone: 'neutral',
      role: 'status',
      text: 'A newer version is on its way',
      detail: `${countLabel(o.node.changing, 'file')} changing on ${o.deviceName}`,
    }
  }
  if (serving) return null
  const why = o.online
    ? `its folder on ${o.deviceName} is on another disk`
    : `${o.deviceName} is asleep`
  if (o.cloud) {
    return {
      state: 'member-available',
      tone: 'neutral',
      role: 'status',
      text: 'Available from its holders',
      detail: `${SpacewaveCloudHolder} serves it while ${why}.`,
      holders,
    }
  }
  return {
    state: 'member-unavailable',
    tone: 'warning',
    role: 'alert',
    text: 'Unavailable: no holder can serve it now',
    detail: `You can still open files already on this device, and the rest once ${o.online ? 'the owner resets the folder' : `${o.deviceName} wakes`}.`,
    holders,
  }
}

// indexingDetail counts what a full sync linked, or nothing before its first
// batch.
function indexingDetail(
  node: Extract<LinkedNode, { kind: 'indexing' }>,
): string | undefined {
  if (node.files === null || node.bytes === null) return undefined
  return `${countLabel(node.files, 'file')} · ${formatBytes(node.bytes)}`
}

// countLabel joins a count to its noun.
function countLabel(n: number, noun: string): string {
  return `${n.toLocaleString('en-US')} ${noun}${n === 1 ? '' : 's'}`
}

// formatBytes writes a byte count in decimal units.
export function formatBytes(bytes: number): string {
  const units = ['B', 'KB', 'MB', 'GB', 'TB']
  let value = bytes
  let unit = 0
  while (value >= 1000 && unit < units.length - 1) {
    value /= 1000
    unit++
  }
  const digits = unit === 0 || value >= 100 ? 0 : 1
  return `${value.toFixed(digits)} ${units[unit]}`
}

// parseControlLabel reads the node ID labelling a Flowgraph's controls
// edge, which Go writes with strconv.Quote. Node IDs are plain ASCII, so JSON
// reads the quoted form; an unquoted label is the ID itself.
export function parseControlLabel(label: string | undefined): string {
  if (!label) return ''
  if (!label.startsWith('"')) return label
  try {
    const id: unknown = JSON.parse(label)
    return typeof id === 'string' ? id : ''
  } catch {
    return ''
  }
}

// pathShowsLink reports whether the Drive path at path shows the linked folder
// at dest: the folder itself, a path inside it, or one of its parents.
export function pathShowsLink(path: string, dest: string): boolean {
  const p = trimSlashes(path)
  const d = trimSlashes(dest)
  if (!p || !d || p === d) return true
  return p.startsWith(d + '/') || d.startsWith(p + '/')
}

// trimSlashes drops leading and trailing slashes.
function trimSlashes(path: string): string {
  return path.replace(/^\/+|\/+$/g, '')
}
