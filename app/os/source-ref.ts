import { Hash } from '@go/github.com/s4wave/spacewave/net/hash/hash.pb.js'

// Source references the authoring service imports, per the bridge contract:
// "<world-object-key>@<pin>", where the key names a Git Repo, Git Worktree or
// UnixFS directory in this Space and the pin fixes its content. A Repo pin is
// a 40 character commit SHA. A Worktree pin is the hex of its workdir's
// UnixFS root hash, never its head commit, which uncommitted changes drift
// from; a UnixFS pin is the hex of its root hash. The service refuses host
// paths and unpinned sources; sourceProblem words each refusal for a person.

/** SourceKind is the Space object type a project source is read from. */
export type SourceKind = 'repo' | 'worktree' | 'unixfs'

/** isCommitSha reports whether pin is a full lowercase Git commit SHA. */
export function isCommitSha(pin: string): boolean {
  return /^[0-9a-f]{40}$/.test(pin)
}

/** formatSourceRef joins an object key and its pin. */
export function formatSourceRef(key: string, pin: string): string {
  return `${key}@${pin}`
}

/** unixfsPin is the pin of a UnixFS root: the hex of its encoded Hash. */
export function unixfsPin(hash: Hash): string {
  let out = ''
  for (const b of Hash.toBinary(hash)) out += b.toString(16).padStart(2, '0')
  return out
}

/** SourceProblemKind names each refusal the authoring service can send. */
type SourceProblemKind =
  | 'hostPath'
  | 'unpinned'
  | 'pinMismatch'
  | 'notFound'
  | 'unsupported'
  | 'denied'
  | 'readOnly'
  | 'symlink'
  | 'notSkiffOS'
  | 'stale'
  | 'unavailable'
  | 'other'

/** SourceProblem is a refused import: what happened and what to do. */
export interface SourceProblem {
  kind: SourceProblemKind
  text: string
}

// problems maps a phrase of each bridge error to its explanation. The bridge
// wraps its errors, so the phrase is matched anywhere in the message.
const problems: [string, SourceProblemKind, string][] = [
  [
    'host filesystem paths are forbidden',
    'hostPath',
    'Choose a Git repository or folder in this Space. Paths on a computer cannot be imported.',
  ],
  [
    'must include an immutable revision pin',
    'unpinned',
    'Choose a commit or folder version to pin the source to.',
  ],
  [
    'does not match Space World object',
    'pinMismatch',
    'The pinned version no longer matches this source. Choose its version again.',
  ],
  [
    'source object not found',
    'notFound',
    'The source is no longer in this Space. Choose another one.',
  ],
  [
    'must be a Git Repo, Git Worktree, or UnixFS directory',
    'unsupported',
    'Only a Git repository, a worktree or a folder can be a project source.',
  ],
  [
    'caller is not authorized',
    'denied',
    'You do not have access to this Space.',
  ],
  [
    'write authority is required',
    'readOnly',
    'You can read this Space but not change it, so you cannot import a source.',
  ],
  [
    'escaping symlink',
    'symlink',
    'The source has a link that points outside it. Remove the link and try again.',
  ],
  [
    'import skiffos project',
    'notSkiffOS',
    'The Worker could not read a SkiffOS project from this source.',
  ],
]

/** sourceProblem explains a refused import or layer preview. */
export function sourceProblem(err: unknown): SourceProblem {
  const message = err instanceof Error ? err.message : String(err)
  for (const [phrase, kind, text] of problems) {
    if (message.includes(phrase)) return { kind, text }
  }
  return { kind: 'other', text: message }
}
