import { useCallback, useState, type FormEvent } from 'react'

import type { GitWorktreeHandle } from '@s4wave/sdk/git/worktree.js'
import {
  useStateAtom,
  useStateNamespace,
} from '@s4wave/web/state/persist-store.js'
import { DashboardButton } from '@s4wave/web/ui/DashboardButton.js'
import { Input } from '@s4wave/web/ui/input.js'
import { toast } from '@s4wave/web/ui/toast.js'

import { gitErrorText } from '../git-copy.js'

// CommitAuthor is who the commits are recorded under.
interface CommitAuthor {
  name: string
  email: string
}

// noAuthor is the author before the person has named one.
const noAuthor: CommitAuthor = { name: '', email: '' }

// CommitFormProps are props for the CommitForm component.
export interface CommitFormProps {
  handle: GitWorktreeHandle
  // stagedCount is the number of staged files.
  stagedCount: number
  // unstagedPaths are the changed and new files that are not staged.
  unstagedPaths: string[]
  // onCommitted runs after a commit is recorded.
  onCommitted?: () => void
}

/**
 * CommitForm records the staged files as one commit, or every changed file
 * when none is staged. It asks for the author once and remembers them, since
 * Git records a name and email in every commit.
 */
export function CommitForm({
  handle,
  stagedCount,
  unstagedPaths,
  onCommitted,
}: CommitFormProps) {
  const [author, setAuthor] = useStateAtom<CommitAuthor>(
    useStateNamespace(['git-author']),
    'author',
    noAuthor,
  )
  const [draft, setDraft] = useState<CommitAuthor | null>(null)
  const [message, setMessage] = useState('')
  const [busy, setBusy] = useState(false)

  // The fields stay open while the person edits them, and until a commit has
  // recorded an author.
  const known = author.name !== '' && author.email !== ''
  const fields = draft ?? (known ? null : author)
  const name = (fields ?? author).name.trim()
  const email = (fields ?? author).email.trim()
  const ready = message.trim() !== '' && name !== '' && email !== ''
  const all = stagedCount === 0
  const files = all ? unstagedPaths.length : stagedCount
  const count = `${files} ${files === 1 ? 'file' : 'files'}`

  const handleSubmit = useCallback(
    async (event: FormEvent) => {
      event.preventDefault()
      if (!ready || busy) return
      setBusy(true)
      try {
        if (all) await handle.stageFiles(unstagedPaths)
        const resp = await handle.commitFiles({
          message: message.trim(),
          authorName: name,
          authorEmail: email,
        })
        setAuthor({ name, email })
        setDraft(null)
        setMessage('')
        onCommitted?.()
        toast.success(
          resp.branchRef ? `Committed to ${resp.branchRef}` : 'Committed',
        )
      } catch (err: unknown) {
        toast.error(gitErrorText('save', err))
      } finally {
        setBusy(false)
      }
    },
    [
      all,
      busy,
      email,
      handle,
      message,
      name,
      onCommitted,
      ready,
      setAuthor,
      unstagedPaths,
    ],
  )

  return (
    <form
      className="border-foreground/8 flex flex-col gap-2 border-b px-3 py-2"
      onSubmit={(event) => void handleSubmit(event)}
    >
      <Input
        aria-label="Commit message"
        placeholder="Describe what changed"
        value={message}
        disabled={busy}
        onChange={(event) => setMessage(event.target.value)}
      />
      {fields && (
        <div className="grid grid-cols-2 gap-2">
          <Input
            aria-label="Author name"
            placeholder="Your name"
            autoComplete="name"
            value={fields.name}
            disabled={busy}
            onChange={(event) =>
              setDraft({ ...fields, name: event.target.value })
            }
          />
          <Input
            aria-label="Author email"
            placeholder="Your email"
            type="email"
            autoComplete="email"
            value={fields.email}
            disabled={busy}
            onChange={(event) =>
              setDraft({ ...fields, email: event.target.value })
            }
          />
        </div>
      )}
      <div className="flex min-w-0 items-center gap-2">
        {!fields && (
          <button
            type="button"
            title={`${author.name} <${author.email}>`}
            aria-label={`Change author, now ${author.name}`}
            className="text-foreground-alt hover:text-foreground min-w-0 truncate text-xs"
            onClick={() => setDraft(author)}
          >
            as {author.name}
          </button>
        )}
        <DashboardButton
          type="submit"
          variant="primary"
          icon={null}
          disabled={!ready || busy}
          className="ml-auto shrink-0"
        >
          {busy
            ? 'Committing…'
            : all
              ? `Commit all ${count}`
              : `Commit ${count}`}
        </DashboardButton>
      </div>
    </form>
  )
}
