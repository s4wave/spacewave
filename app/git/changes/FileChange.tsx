import {
  useResource,
  type Resource,
} from '@aptre/bldr-sdk/hooks/useResource.js'
import type { FSHandle } from '@s4wave/sdk/unixfs/handle.js'
import { FileStatusCode } from '@s4wave/sdk/git/worktree.pb.js'
import { unixFSHandleTextContentMaxBytes } from '@s4wave/web/hooks/useUnixFSHandle.js'

import { GitFileDiff } from '../commits/GitDiffPatch.js'
import { gitErrorText } from '../git-copy.js'

// FileChangeSources are the two trees a changed file is compared between.
export interface FileChangeSources {
  // committed is the tree of the checked out commit.
  committed: Resource<FSHandle>
  // workdir holds the files as they are now.
  workdir: Resource<FSHandle>
}

// FileChangeProps are props for the FileChange component.
export interface FileChangeProps extends FileChangeSources {
  path: string
  code: FileStatusCode
  // onOpen opens the file itself. Unset for a file the workdir lacks.
  onOpen?: () => void
}

// readText reads one side of the comparison, or null for a file that is not
// text or is too large to compare.
async function readText(
  root: FSHandle | null,
  path: string,
  signal: AbortSignal,
): Promise<string | null> {
  if (!root) return ''
  const { handle } = await root.lookupPath(path, signal)
  try {
    const limit = BigInt(unixFSHandleTextContentMaxBytes)
    const { data, eof } = await handle.readAt(0n, limit, signal)
    if (!eof && BigInt(data.length) >= limit) return null
    if (data.includes(0)) return null
    return new TextDecoder().decode(data)
  } finally {
    handle.release()
  }
}

/**
 * FileChange shows what changed in one file since the last commit. The status
 * code says which side lacks the file: a new file has no committed text, and a
 * deleted file has no text now.
 */
export function FileChange({
  path,
  code,
  committed,
  workdir,
  onOpen,
}: FileChangeProps) {
  const inCommit =
    code === FileStatusCode.MODIFIED ||
    code === FileStatusCode.DELETED ||
    code === FileStatusCode.UPDATED_BUT_UNMERGED
  const inWorkdir = code !== FileStatusCode.DELETED
  const texts = useResource(
    [committed, workdir],
    async ([oldRoot, newRoot], signal) => {
      if ((inCommit && !oldRoot) || (inWorkdir && !newRoot)) return null
      const [before, after] = await Promise.all([
        readText(inCommit ? oldRoot : null, path, signal),
        readText(inWorkdir ? newRoot : null, path, signal),
      ])
      return { before, after }
    },
    [path, inCommit, inWorkdir],
  )

  const { before, after } = texts.value ?? {}
  return (
    <div className="border-foreground/6 bg-background-card/30 mr-3 mb-2 ml-9 overflow-hidden rounded-lg border">
      {texts.error ? (
        <p role="alert" className="text-destructive px-3 py-2 text-xs">
          {gitErrorText('change', texts.error)}
        </p>
      ) : !texts.value ? (
        <p className="text-foreground-alt px-3 py-2 text-xs">
          Loading changes…
        </p>
      ) : typeof before !== 'string' || typeof after !== 'string' ? (
        <p className="text-foreground-alt px-3 py-2 text-xs">
          This file is not text, or is too large to compare.
        </p>
      ) : before === after ? (
        <p className="text-foreground-alt px-3 py-2 text-xs">
          No line changes to show.
        </p>
      ) : (
        <GitFileDiff path={path} before={before} after={after} />
      )}
      {onOpen && (
        <button
          type="button"
          className="border-foreground/6 text-brand hover:text-brand/80 w-full border-t px-3 py-1.5 text-left text-xs"
          onClick={onOpen}
        >
          Open file
        </button>
      )}
    </div>
  )
}
