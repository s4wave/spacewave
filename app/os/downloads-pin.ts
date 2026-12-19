import type { SkiffOSWorkspace } from '@go/github.com/s4wave/spacewave/os/workspace/workspace.pb.js'

import type {
  Listing,
  PinOption,
  SourceOption,
  SpaceSource,
} from './project-sources.js'

// An OS Config's offline downloads pin names one UnixFS folder in this
// Space holding Buildroot download archives, at one immutable root. The
// Worker mounts it read-only for a build and refuses the build when the
// folder is missing, is not UnixFS, or no longer has the pinned root. A
// host volume is refused here too: its contents live on a computer's disk
// and change without a new root, so no pin can hold them still. This
// file derives what the editor shows from the saved pair and what the
// Space holds now, so a person sees each refusal before asking for a build.

/** DownloadsPin is the saved folder key and root pin; either may be empty. */
export interface DownloadsPin {
  key: string
  revision: string
}

/** DownloadsProblem names each reason the Worker would refuse the pin. */
type DownloadsProblem =
  | 'noKey'
  | 'hostPath'
  | 'notFound'
  | 'notFolder'
  | 'hostVolume'
  | 'empty'
  | 'noRevision'
  | 'changed'

/**
 * DownloadsCheck is the offline downloads pin as the editor shows it:
 * none, being checked against the Space, unreadable, ready, or refused.
 * current is the folder's root now, when pinning it would fix the problem.
 */
export type DownloadsCheck =
  | { kind: 'none' }
  | { kind: 'checking'; pin: DownloadsPin }
  | {
      kind: 'unreadable'
      pin: DownloadsPin
      message: string
      retry?: () => void
    }
  | { kind: 'ready'; pin: DownloadsPin }
  | {
      kind: 'problem'
      pin: DownloadsPin
      problem: DownloadsProblem
      current?: string
    }

/** downloadsPin reads the saved pair from an OS Config. */
export function downloadsPin(ws: SkiffOSWorkspace): DownloadsPin {
  return {
    key: ws.downloadsSourceKey ?? '',
    revision: ws.downloadsRevision ?? '',
  }
}

/**
 * setDownloads pins a folder at one root, keeping every other field and
 * source pin of the OS Config.
 */
export function setDownloads(
  ws: SkiffOSWorkspace,
  pin: DownloadsPin,
): SkiffOSWorkspace {
  return { ...ws, downloadsSourceKey: pin.key, downloadsRevision: pin.revision }
}

/** clearDownloads removes both fields, keeping everything else. */
export function clearDownloads(ws: SkiffOSWorkspace): SkiffOSWorkspace {
  return { ...ws, downloadsSourceKey: undefined, downloadsRevision: undefined }
}

/**
 * validDownloadsKey reports whether a key is a Space object key the Worker
 * accepts: the same rule as os/build/service ValidateWorldObjectKey, which
 * refuses host paths, URIs, drive letters and dot traversal.
 */
export function validDownloadsKey(raw: string): boolean {
  const key = raw.trim()
  if (!key || key.includes('\\') || key.includes('\u0000')) return false
  if (/^[/~.]/.test(key) || /^[A-Za-z]:/.test(key)) return false
  if (key.includes('://') || key.toLowerCase().startsWith('file:')) return false
  if (key.endsWith('/')) return false
  return key
    .split('/')
    .every((seg) => seg !== '' && seg !== '.' && seg !== '..')
}

/** downloadsFolders keeps the UnixFS folders a downloads pin can name. */
export function downloadsFolders(
  list: Listing<SpaceSource>,
): Listing<SourceOption> {
  if (list.state !== 'loaded') return list
  const items: SourceOption[] = []
  for (const s of list.items)
    if (s.kind === 'unixfs') items.push({ key: s.key, kind: s.kind })
  return { state: 'loaded', items }
}

/**
 * downloadsSource is the folder the saved key names, when the Space lists
 * it as UnixFS; its current root is read for the check.
 */
export function downloadsSource(
  ws: SkiffOSWorkspace,
  sources: Listing<SpaceSource>,
): SourceOption | undefined {
  const key = (ws.downloadsSourceKey ?? '').trim()
  if (!key || sources.state !== 'loaded') return undefined
  const found = sources.items.find((s) => s.key === key)
  return found?.kind === 'unixfs' ? { key, kind: 'unixfs' } : undefined
}

/**
 * checkDownloads derives the check from the saved pair, the Space's
 * importable objects, and the named folder's current root. It is ready
 * only when the folder exists as UnixFS and its root equals the pin.
 */
export function checkDownloads(
  ws: SkiffOSWorkspace,
  sources: Listing<SpaceSource>,
  current: Listing<PinOption>,
): DownloadsCheck {
  const pin = downloadsPin(ws)
  if (!pin.key && !pin.revision) return { kind: 'none' }
  const refuse = (problem: DownloadsProblem, now?: string): DownloadsCheck => ({
    kind: 'problem',
    pin,
    problem,
    current: now,
  })
  if (!pin.key.trim()) return refuse('noKey')
  if (!validDownloadsKey(pin.key)) return refuse('hostPath')
  if (sources.state === 'loading') return { kind: 'checking', pin }
  if (sources.state === 'failed')
    return {
      kind: 'unreadable',
      pin,
      message: sources.message,
      retry: sources.retry,
    }
  const key = pin.key.trim()
  const found = sources.items.find((s) => s.key === key)
  if (!found) return refuse('notFound')
  if (found.kind === 'hostVolume') return refuse('hostVolume')
  if (found.kind !== 'unixfs') return refuse('notFolder')
  if (current.state === 'loading') return { kind: 'checking', pin }
  if (current.state === 'failed')
    return {
      kind: 'unreadable',
      pin,
      message: current.message,
      retry: current.retry,
    }
  const now = current.items[0]?.pin
  if (!now) return refuse('empty')
  if (!pin.revision) return refuse('noRevision', now)
  if (pin.revision !== now) return refuse('changed', now)
  return { kind: 'ready', pin }
}

/** downloadsText says what a check means and what to do about it. */
export function downloadsText(check: DownloadsCheck): string {
  switch (check.kind) {
    case 'none':
      return 'No offline downloads. Buildroot downloads each archive while it builds.'
    case 'checking':
      return 'Checking the downloads folder in this Space…'
    case 'unreadable':
      return `Could not check the downloads folder: ${check.message}`
    case 'ready':
      return 'Builds read Buildroot archives from this folder at this version.'
    case 'problem':
      return problemText[check.problem](check.pin.key.trim())
  }
}

const problemText: Record<DownloadsProblem, (key: string) => string> = {
  noKey: () =>
    'A downloads version is saved without a folder, so builds are refused. Choose a folder or clear offline downloads.',
  hostPath: (key) =>
    `"${key}" is not a Space object key, so builds are refused. Paths on a computer cannot be used; choose a folder in this Space.`,
  notFound: (key) =>
    `"${key}" is not in this Space, so builds are refused. Choose another folder or clear offline downloads.`,
  notFolder: (key) =>
    `"${key}" is a Git source, not a folder, so builds are refused. Choose a folder holding Buildroot download archives.`,
  hostVolume: (key) =>
    `"${key}" is a folder on a computer's disk, whose contents change without a new version, so builds are refused. Copy the archives into a folder in this Space and choose that.`,
  empty: (key) =>
    `"${key}" has no contents yet, so it cannot be pinned. Add the download archives, or choose another folder.`,
  noRevision: (key) =>
    `"${key}" is chosen without a version, so builds are refused. Pin its current contents.`,
  changed: (key) =>
    `"${key}" changed since it was pinned, so builds are refused. Pin its current contents, or choose another folder.`,
}
