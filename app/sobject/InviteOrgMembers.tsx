import { useCallback, useMemo, useState } from 'react'
import { LuCheck, LuPlus, LuSearch } from 'react-icons/lu'

import type { OrgMemberInfo } from '@s4wave/sdk/provider/spacewave/spacewave.pb.js'
import type { Session } from '@s4wave/sdk/session/session.js'
import { cn } from '@s4wave/web/style/utils.js'
import { fieldClass } from '@s4wave/web/ui/field-classes.js'
import { Spinner } from '@s4wave/web/ui/loading/Spinner.js'

import { enrollOutcomeText } from './enroll-outcome-text.js'
import { participantRoles, type InviteRole } from './invite-flow.js'

interface InviteOrgMembersProps {
  session: Session | null
  spaceId: string
  members: OrgMemberInfo[]
  loading?: boolean
  // role is the access a chosen member gets.
  role: InviteRole
}

// InviteOrgMembers lists the organization's members with a search. Pressing one
// adds them to the Space at once.
export function InviteOrgMembers({
  session,
  spaceId,
  members,
  loading,
  role,
}: InviteOrgMembersProps) {
  const [search, setSearch] = useState('')
  const [enrolling, setEnrolling] = useState<string | null>(null)
  const [enrolled, setEnrolled] = useState<ReadonlyMap<string, string>>(
    () => new Map(),
  )
  const [error, setError] = useState<string | null>(null)

  const filtered = useMemo(() => {
    const query = search.trim().toLowerCase()
    if (!query) return members
    return members.filter((member) =>
      [member.entityId, member.subjectId, member.roleId].some((text) =>
        text?.toLowerCase().includes(query),
      ),
    )
  }, [members, search])

  const handleEnroll = useCallback(
    async (accountId: string, name: string) => {
      if (!session || enrolling) return
      setEnrolling(accountId)
      setError(null)
      try {
        const resp = await session.spacewave.enrollSpaceMember(
          spaceId,
          accountId,
          participantRoles[role],
        )
        const results = resp.results ?? []
        if (results.length === 0) throw new Error('no active sessions')
        const failed = results.find((r) => r.error)
        if (failed?.error) throw new Error(failed.error)
        const outcome = enrollOutcomeText(name, results)
        if (!outcome) throw new Error(`Could not add ${name}`)
        setEnrolled((prev) => new Map(prev).set(accountId, outcome))
      } catch (err) {
        const message =
          err instanceof Error ? err.message : `Could not add ${name}`
        // A member is added through a device they are signed in on.
        const signedOut =
          message.includes('no participant peers') ||
          message.includes('no active')
        setError(
          signedOut
            ? `${name} is not signed in on any device. Send them a link instead.`
            : message,
        )
      } finally {
        setEnrolling(null)
      }
    },
    [session, spaceId, enrolling, role],
  )

  return (
    <div className="space-y-2">
      <div className="relative">
        <LuSearch
          aria-hidden
          className="text-foreground-alt/60 pointer-events-none absolute inset-y-0 left-3 my-auto size-4"
        />
        <input
          aria-label="Search org members"
          value={search}
          onChange={(e) => setSearch(e.target.value)}
          placeholder="Search org members…"
          className={cn(fieldClass, 'pl-9')}
        />
      </div>
      <div className="border-foreground/6 divide-foreground/6 max-h-56 divide-y overflow-y-auto rounded-md border">
        {filtered.length === 0 && (
          <p className="text-foreground-alt/70 px-3 py-3 text-xs">
            {loading
              ? 'Loading org members…'
              : search
                ? 'No matching members'
                : 'No org members'}
          </p>
        )}
        {filtered.map((member) => {
          const accountId = member.subjectId ?? ''
          const name = member.entityId || accountId || 'Unknown member'
          return (
            <OrgMemberRow
              key={member.id}
              name={name}
              accountId={accountId}
              owner={member.roleId === 'org:owner'}
              outcome={enrolled.get(accountId)}
              adding={enrolling === accountId}
              disabled={!session}
              onAdd={() => void handleEnroll(accountId, name)}
            />
          )
        })}
      </div>
      {error && (
        <p role="alert" className="text-destructive text-xs break-words">
          {error}
        </p>
      )}
    </div>
  )
}

// OrgMemberRow is one member: their name, their place in the organization or
// what adding them did, and the state of adding them at the right edge.
function OrgMemberRow({
  name,
  accountId,
  owner,
  outcome,
  adding,
  disabled,
  onAdd,
}: {
  name: string
  accountId: string
  owner: boolean
  outcome?: string
  adding: boolean
  disabled: boolean
  onAdd: () => void
}) {
  const added = outcome !== undefined
  return (
    <button
      type="button"
      title={accountId}
      disabled={added || adding || disabled}
      onClick={onAdd}
      className="enabled:hover:bg-foreground/4 focus-visible:outline-brand flex min-h-11 w-full items-center gap-3 px-3 py-1.5 text-left transition-colors focus-visible:outline-2 focus-visible:-outline-offset-2 enabled:cursor-pointer"
    >
      <span className="min-w-0 flex-1">
        <span className="text-foreground block truncate text-sm font-medium">
          {name}
        </span>
        <span
          className={cn(
            'block truncate text-xs',
            added ? 'text-success' : 'text-foreground-alt/70',
          )}
        >
          {outcome ?? (owner ? 'Owner' : 'Member')}
        </span>
      </span>
      <span
        aria-hidden
        className="text-foreground-alt flex size-4 shrink-0 items-center justify-center"
      >
        {adding ? (
          <Spinner />
        ) : added ? (
          <LuCheck className="text-success size-4" />
        ) : (
          <LuPlus className="size-4" />
        )}
      </span>
    </button>
  )
}
