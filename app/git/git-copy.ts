// GitRead is a read or write a Git viewer reports when it fails.
export type GitRead =
  | 'repository'
  | 'worktree'
  | 'files'
  | 'workdir'
  | 'latest'
  | 'commit'
  | 'diff'
  | 'history'
  | 'older'
  | 'stage'
  | 'unstage'
  | 'save'
  | 'change'

// gitReadLeads name what did not happen before the error's own words.
const gitReadLeads: Record<GitRead, string> = {
  repository: "Couldn't open this repository",
  worktree: "Couldn't open this worktree",
  files: "Couldn't load these files",
  workdir: "Couldn't load the working files",
  latest: "Couldn't load the latest commit",
  commit: "Couldn't load this commit",
  diff: "Couldn't load this commit's changes",
  history: "Couldn't load the history",
  older: "Couldn't load older commits",
  stage: "Couldn't stage the file",
  unstage: "Couldn't unstage the file",
  save: "Couldn't commit these files",
  change: "Couldn't compare this file",
}

// gitErrorText words a failure for the owner: what did not happen, then the
// error's own words when it has any.
export function gitErrorText(read: GitRead, err: unknown): string {
  const lead = gitReadLeads[read]
  const message = (
    err instanceof Error ? err.message : typeof err === 'string' ? err : ''
  ).trim()
  return message ? `${lead}: ${message}` : `${lead}.`
}

// gitShortHash is the seven-character form of a commit hash people read.
export function gitShortHash(hash: string | null | undefined): string {
  return (hash ?? '').slice(0, 7)
}
