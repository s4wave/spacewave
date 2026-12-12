import { useCallback, useState } from 'react'
import { LuChevronRight, LuPlus } from 'react-icons/lu'

import type { Session } from '@s4wave/sdk/session/session.js'
import { useResourceValue } from '@aptre/bldr-sdk/hooks/useResource.js'
import {
  SessionContext,
  useSessionNavigate,
} from '@s4wave/web/contexts/resource-contexts.js'
import { SpacewaveOrgListContext } from '@s4wave/web/contexts/spacewave-org-list-context.js'
import { useSessionInfo } from '@s4wave/web/hooks/useSessionInfo.js'
import { DashboardButton } from '@s4wave/web/ui/DashboardButton.js'
import {
  SettingsCard,
  SettingsSection,
} from '@s4wave/web/ui/SettingsSection.js'
import { LoadingInline } from '@s4wave/web/ui/loading/LoadingInline.js'
import { Spinner } from '@s4wave/web/ui/loading/Spinner.js'
import { cn } from '@s4wave/web/style/utils.js'

export interface OrganizationsSectionProps {
  onNavigateToOrganization?: (orgId: string) => void
}

// OrganizationsSection lists the person's organizations in a card, each
// opening its page, with New organization beside the heading.
export function OrganizationsSection({
  onNavigateToOrganization,
}: OrganizationsSectionProps) {
  const navigateSession = useSessionNavigate()

  const sessionResource = SessionContext.useContext()
  const session = useResourceValue(sessionResource)
  const { isCloud, hasOrganizations } = useSessionInfo(session)
  const supportsOrganizations = hasOrganizations ?? isCloud

  const orgList = SpacewaveOrgListContext.useContextSafe()
  const orgs = orgList?.organizations ?? []
  const loading = orgList?.loading ?? false

  const [showCreate, setShowCreate] = useState(false)

  const handleOpenOrganization = (orgId: string) => {
    if (onNavigateToOrganization) {
      onNavigateToOrganization(orgId)
      return
    }
    navigateSession({ path: `org/${orgId}/` })
  }

  if (!supportsOrganizations && !orgList) return null

  return (
    <SettingsSection
      title="Organizations"
      action={
        !showCreate && (
          <DashboardButton
            icon={<LuPlus aria-hidden className="size-3.5" />}
            onClick={() => setShowCreate(true)}
          >
            New organization
          </DashboardButton>
        )
      }
    >
      <SettingsCard>
        {loading && (
          <div className="px-3.5 py-3">
            <LoadingInline
              label="Loading organizations"
              tone="muted"
              size="sm"
            />
          </div>
        )}
        {!loading && orgs.length === 0 && !showCreate && (
          <p className="text-foreground-alt px-3.5 py-3 text-xs">
            No organizations yet.
          </p>
        )}
        {!loading &&
          orgs.map((org) => (
            <button
              type="button"
              key={org.id}
              onClick={() => handleOpenOrganization(org.id ?? '')}
              className="hover:bg-foreground/5 flex w-full cursor-pointer items-center justify-between gap-3 px-3.5 py-3 text-left transition-colors"
            >
              <span className="text-foreground truncate text-xs">
                {org.displayName || org.id}
              </span>
              <LuChevronRight
                aria-hidden
                className="text-foreground-alt/50 size-3.5 shrink-0"
              />
            </button>
          ))}
        {showCreate && (
          <div className="p-3.5">
            <CreateOrganizationForm
              session={session}
              onClose={() => setShowCreate(false)}
            />
          </div>
        )}
      </SettingsCard>
    </SettingsSection>
  )
}

// CreateOrganizationForm collects an organization name and creates the
// organization. It owns the draft state, so closing the form discards the
// draft and any error.
function CreateOrganizationForm({
  session,
  onClose,
}: {
  session: Session | null | undefined
  onClose: () => void
}) {
  const [orgName, setOrgName] = useState('')
  const [creating, setCreating] = useState(false)
  const [error, setError] = useState<string | null>(null)
  const trimmedOrgName = orgName.trim()
  const handleOrgNameInputRef = useCallback((node: HTMLInputElement | null) => {
    node?.focus()
  }, [])

  const handleCreate = async () => {
    if (!session || !trimmedOrgName || creating) return
    setCreating(true)
    setError(null)
    try {
      await session.spacewave.createOrganization(trimmedOrgName)
      onClose()
    } catch (err) {
      setError(
        err instanceof Error ? err.message : 'Failed to create organization',
      )
      setCreating(false)
    }
  }

  return (
    <div className="space-y-2">
      <input
        ref={handleOrgNameInputRef}
        value={orgName}
        disabled={creating}
        aria-busy={creating}
        aria-label="Organization name"
        onChange={(e) => {
          setOrgName(e.target.value)
          setError(null)
        }}
        placeholder="Organization name"
        className={cn(
          'border-foreground/20 bg-background/30 text-foreground placeholder:text-foreground-alt/50 w-full rounded-md border px-3 py-1.5 text-xs transition-colors outline-none',
          'focus:border-brand/50',
        )}
        onKeyDown={(e) => {
          if (e.nativeEvent.isComposing) return
          if (e.key === 'Enter' && trimmedOrgName && !creating) {
            void handleCreate()
          }
        }}
      />
      {creating && (
        <div className="text-foreground-alt flex items-center gap-1.5 text-xs">
          <Spinner size="sm" />
          <span>Creating organization…</span>
        </div>
      )}
      {error && <p className="text-destructive text-xs">{error}</p>}
      <div className="flex gap-2">
        <button
          type="button"
          onClick={() => void handleCreate()}
          disabled={creating || !trimmedOrgName}
          aria-busy={creating}
          className={cn(
            'flex-1 rounded-md border py-1.5 text-xs transition-all',
            'border-brand/30 bg-brand/10 hover:bg-brand/20',
            'disabled:cursor-not-allowed disabled:opacity-50',
          )}
        >
          {creating ? 'Creating…' : 'Create'}
        </button>
        <button
          type="button"
          onClick={onClose}
          disabled={creating}
          className="border-foreground/10 hover:bg-foreground/5 flex-1 rounded-md border py-1.5 text-xs transition"
        >
          Cancel
        </button>
      </div>
    </div>
  )
}
