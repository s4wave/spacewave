import { RepoTypeID } from '@go/github.com/s4wave/spacewave/db/git/block/git_typeid.pb.js'
import type { GetRepoInfoResponse } from '@s4wave/sdk/git/repo.pb.js'
import type { GetWorktreeInfoResponse } from '@s4wave/sdk/git/worktree.pb.js'
import { escapeObjectKey } from '@s4wave/sdk/space/object-uri.js'
import { ObjectLink } from '@s4wave/web/object/ObjectLink.js'
import { cn } from '@s4wave/web/style/utils.js'
import { CopyButton } from '@s4wave/web/ui/CopyButton.js'
import { FactList, FactRow, factGrid } from '@s4wave/web/ui/FactList.js'

// gitCloneAddress is the spacewave:// address Git clones the repository
// object from: spacewave:///u/<session>/so/<space>/-/<key>, with the Space and
// key escaped for ParseSpacewaveURI, the Git remote's parser. It is null
// without a session, Space or key.
export function gitCloneAddress(
  sessionIndex: number,
  spaceId: string | undefined,
  objectKey: string,
): string | null {
  if (!sessionIndex || !spaceId || !objectKey) return null
  return `spacewave:///u/${sessionIndex}/so/${encodeURIComponent(spaceId)}/-/${escapeObjectKey(objectKey)}`
}

// GitCloneFact is the Clone fact: the address, shortened in its middle, and
// a press that copies it whole.
export function GitCloneFact({ address }: { address: string }) {
  return (
    <FactRow
      label="Clone"
      value={address}
      control={<CopyButton text={address} label="Copy clone address" />}
    />
  )
}

// GitRepoFactsProps configures GitRepoFacts.
interface GitRepoFactsProps {
  // info is the repository's info, or null while the info loads.
  info: GetRepoInfoResponse | null | undefined
  // cloneAddress is the address from gitCloneAddress, or null.
  cloneAddress: string | null
}

/**
 * GitRepoFacts lists a repository's facts for its side column and Details:
 * Head, the commit HEAD resolves to with its subject under it, and Clone.
 */
export function GitRepoFacts({ info, cloneAddress }: GitRepoFactsProps) {
  // Take the subject from the last commit when HEAD resolves to that commit.
  const head = info?.headCommitHash
  const last = info?.lastCommit
  const subject =
    last?.hash === head ? last?.message?.split('\n', 1)[0] : undefined

  return (
    <>
      {head ? <FactRow label="Head" value={head} sub={subject} /> : null}
      {cloneAddress ? <GitCloneFact address={cloneAddress} /> : null}
    </>
  )
}

// GitCloneAction is the Clone fact under a centered state, so the clone
// address is one press away even where the viewer shows no repository.
export function GitCloneAction({ address }: { address: string | null }) {
  if (!address) return null
  return (
    <div className="mt-3 w-full max-w-xs px-3">
      <FactList dense>
        <GitCloneFact address={address} />
      </FactList>
    </div>
  )
}

// GitObjectFactProps configures a GitObjectFact.
interface GitObjectFactProps {
  label: string
  objectKey: string
  objectType: string
}

/**
 * GitObjectFact is a fact whose value is another World object, such as a
 * worktree's repository: an ObjectLink that opens the object beside this
 * viewer and carries its own copy and new tab presses.
 */
export function GitObjectFact({
  label,
  objectKey,
  objectType,
}: GitObjectFactProps) {
  return (
    <div className={cn(factGrid, 'items-center py-0.5 text-xs')}>
      <span className="text-foreground-alt min-w-0 truncate select-none">
        {label}
      </span>
      <span className="col-span-2 flex min-w-0">
        <ObjectLink objectKey={objectKey} objectType={objectType} compact />
      </span>
    </div>
  )
}

// GitWorktreeFactsProps configures GitWorktreeFacts.
interface GitWorktreeFactsProps {
  // info is the worktree's info, or null while the info loads.
  info: GetWorktreeInfoResponse | null | undefined
  // cloneAddress is the repository's address from gitCloneAddress, or null.
  cloneAddress: string | null
}

/**
 * GitWorktreeFacts lists a worktree's facts for its Details: the repository
 * it checks out as a link, the checked-out ref and its commit, and the
 * repository's Clone address.
 */
export function GitWorktreeFacts({
  info,
  cloneAddress,
}: GitWorktreeFactsProps) {
  return (
    <>
      {info?.repoObjectKey ? (
        <GitObjectFact
          label="Repository"
          objectKey={info.repoObjectKey}
          objectType={RepoTypeID}
        />
      ) : null}
      {info?.checkedOutRef ? (
        <FactRow
          label="Checked out"
          value={info.checkedOutRef}
          sub={info.headCommitHash || undefined}
        />
      ) : null}
      {cloneAddress ? <GitCloneFact address={cloneAddress} /> : null}
    </>
  )
}
