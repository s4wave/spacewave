import {
  type ComponentType,
  type ReactNode,
  useCallback,
  useState,
} from 'react'
import { useWatchStateRpc } from '@aptre/bldr-react'
import { LuPlus, LuTrash2, LuX } from 'react-icons/lu'

import { useResourceValue } from '@aptre/bldr-sdk/hooks/useResource.js'
import type { BackgroundPlugin } from '@s4wave/core/session/session.pb.js'
import type { Space } from '@s4wave/sdk/space/space.js'
import type { PluginApprovalState } from '@s4wave/sdk/plugin/approval/approval.pb.js'
import { useBackgroundPlugins } from '@s4wave/app/session/useBackgroundPlugins.js'
import {
  usePluginApprovals,
  type PluginApprovals,
} from '@s4wave/app/session/usePluginApprovals.js'
import {
  SpaceContentsContext,
  SpaceContext,
} from '@s4wave/web/contexts/resource-contexts.js'
import { SpaceContainerContext } from '@s4wave/web/contexts/space-container-context.js'
import {
  PluginLifecycleBadge,
  PluginStatusChip,
} from '@s4wave/web/sdk/app/lifecycle.js'
import { isValidSpacePluginId } from '@s4wave/core/space/world/world.js'
import { cn } from '@s4wave/web/style/utils.js'
import { Button } from '@s4wave/web/ui/button.js'
import { DashboardButton } from '@s4wave/web/ui/DashboardButton.js'
import { Input } from '@s4wave/web/ui/input.js'
import { LoadingInline } from '@s4wave/web/ui/loading/LoadingInline.js'
import { Spinner } from '@s4wave/web/ui/loading/Spinner.js'
import {
  SettingsBlock,
  SettingsCard,
  SettingsSection,
} from '@s4wave/web/ui/SettingsSection.js'
import { toast } from '@s4wave/web/ui/toast.js'
import {
  SpaceContentsState,
  WatchSpaceContentsStateRequest,
} from '@s4wave/sdk/space/space.pb.js'

import { pendingApproval } from './plugin-approval.js'
import { PluginApprovalPrompt } from './PluginApprovalPrompt.js'
import { PluginOfferRow } from './PluginOfferRow.js'
import { SpacePluginBuild } from './SpacePluginBuild.js'
import { SpacePluginImport } from './SpacePluginImport.js'

import { KNOWN_SPACE_PLUGINS, knownSpacePlugin } from './known-plugins.js'

// CatalogEntry is one browsable plugin row merging the backend catalog with
// known-plugin presentation metadata (name, icon, fallback description).
interface CatalogEntry {
  id: string
  name: string
  description: string
  icon: ComponentType<{ className?: string }>
  revision: string
}

// catalogSuggestions merges the backend plugin catalog with known-plugin
// presentation metadata, keyed by manifest ID, and returns the entries not yet
// installed sorted by name. The streamed availablePlugins list is the source
// of truth for what is installable. known-plugins supplies name/icon and a
// fallback description, and stands in as the browsable set until the catalog
// syncs.
function catalogSuggestions(
  available: NonNullable<SpaceContentsState['availablePlugins']>,
  installedIds: Set<string>,
): CatalogEntry[] {
  const catalogById = new Map<string, CatalogEntry>()
  for (const known of KNOWN_SPACE_PLUGINS) {
    catalogById.set(known.id, {
      id: known.id,
      name: known.name,
      description: known.description,
      icon: known.icon,
      revision: '',
    })
  }
  for (const plugin of available) {
    const id = plugin.pluginId ?? ''
    if (!id) continue
    const meta = knownSpacePlugin(id)
    catalogById.set(id, {
      id,
      name: meta.name,
      description: plugin.description || meta.description,
      icon: meta.icon,
      revision: plugin.revision ?? '',
    })
  }
  return Array.from(catalogById.values())
    .filter((entry) => !installedIds.has(entry.id))
    .sort((a, b) => a.name.localeCompare(b.name))
}

// BackgroundChoice is the saved background choice for an installed plugin
// that can run in the background.
type BackgroundChoice = 'unconfirmed' | 'running' | 'suspended'

// backgroundChoices maps each background plugin of the Space to the Session's
// saved choice for it.
function backgroundChoices(
  available: NonNullable<SpaceContentsState['availablePlugins']>,
  entries: BackgroundPlugin[],
  spaceId: string,
): Map<string, BackgroundChoice> {
  const choices = new Map<string, BackgroundChoice>()
  for (const plugin of available) {
    if (plugin.background && plugin.pluginId) {
      choices.set(plugin.pluginId, 'unconfirmed')
    }
  }
  for (const entry of entries) {
    const id = entry.pluginId ?? ''
    if (entry.spaceId !== spaceId || !choices.has(id)) continue
    choices.set(id, entry.suspended ? 'suspended' : 'running')
  }
  return choices
}

interface SpacePluginAddPanelProps {
  draftId: string
  draftError: string | null
  pending: string
  canSubmitDraft: boolean
  trimmedDraft: string
  suggestions: CatalogEntry[]
  onDraftChange: (value: string) => void
  onAdd: (pluginId: string) => void
  children?: ReactNode
}

// SpacePluginAddPanel is the card for adding a plugin: manifest entry, then
// the catalog's plugins as rows, then its children. The parent holds the
// mutation and lifecycle state.
function SpacePluginAddPanel({
  draftId,
  draftError,
  pending,
  canSubmitDraft,
  trimmedDraft,
  suggestions,
  onDraftChange,
  onAdd,
  children,
}: SpacePluginAddPanelProps) {
  return (
    <SettingsCard>
      <SettingsBlock>
        <div className="space-y-1.5">
          <label
            htmlFor="space-plugin-id"
            className="text-foreground block text-xs font-medium select-none"
          >
            Plugin manifest ID
          </label>
          <div className="flex items-center gap-2">
            <Input
              id="space-plugin-id"
              value={draftId}
              onChange={(event) => onDraftChange(event.target.value)}
              onKeyDown={(event) => {
                if (event.key === 'Enter' && canSubmitDraft) onAdd(trimmedDraft)
              }}
              aria-invalid={draftError != null}
              placeholder="spacewave-notes"
              disabled={!!pending}
              variant="plugin"
              className="flex-1"
            />
            <Button
              type="button"
              onClick={() => onAdd(trimmedDraft)}
              disabled={!canSubmitDraft}
              variant="brandOutline"
              size="sm"
            >
              {pending !== '' && pending === trimmedDraft ? (
                <Spinner size="sm" />
              ) : (
                'Add'
              )}
            </Button>
          </div>
          {draftError && (
            <p className="text-destructive text-xs">{draftError}</p>
          )}
        </div>
      </SettingsBlock>

      {suggestions.length > 0 && (
        <div className="py-1.5">
          <h3 className="text-foreground-alt px-3.5 py-1.5 text-xs select-none">
            Available plugins
          </h3>
          {suggestions.map((plugin) => (
            <PluginOfferRow
              key={plugin.id}
              name={plugin.name}
              description={plugin.description}
              revision={plugin.revision}
              icon={plugin.icon}
              adding={pending === plugin.id}
              disabled={!!pending}
              onAdd={() => onAdd(plugin.id)}
            />
          ))}
        </div>
      )}

      {children}
    </SettingsCard>
  )
}

// RowEndSlot holds the place of the remove button on a row that has none, so
// the status chip before it sits in one column down the list.
function RowEndSlot() {
  return <span aria-hidden className="size-7 shrink-0" />
}

// PLUGIN_ROW lays a plugin row out as its text and its controls. The text
// keeps PLUGIN_ROW_TEXT's minimum width. Where the controls leave it less, at
// phone width, they wrap to a line of their own and stay at the row's end, so
// the status chips keep their column.
const PLUGIN_ROW = 'flex flex-wrap items-center justify-between gap-x-3 gap-y-2'
const PLUGIN_ROW_TEXT = 'min-w-40 flex-1'
const PLUGIN_ROW_CONTROLS = 'ml-auto flex shrink-0 items-center gap-2'

interface RequestedPluginListProps {
  requestedIds: string[]
  availableIds: Set<string>
  pending: string
  onAdd: (pluginId: string) => void
}

// RequestedPluginList renders plugins something in the Space is waiting to
// load but the Space does not list, as rows of the plugins card. A plugin
// whose manifest is stored in the Space can be added in place. Otherwise the
// row gives the deploy command.
function RequestedPluginList({
  requestedIds,
  availableIds,
  pending,
  onAdd,
}: RequestedPluginListProps) {
  return (
    <>
      {requestedIds.map((id) => {
        const stored = availableIds.has(id)
        const isPending = pending === id
        return (
          <div key={id} className="px-3.5 py-3">
            <div className={PLUGIN_ROW}>
              <div className={PLUGIN_ROW_TEXT}>
                <h3 className="text-foreground truncate text-xs font-medium">
                  {id}
                </h3>
                <p className="text-foreground-alt/60 mt-0.5 text-xs leading-relaxed text-balance">
                  {stored
                    ? 'Waiting to load. Add it to this Space to continue.'
                    : 'Waiting to load. Add it from another Space, or deploy it here.'}
                </p>
              </div>
              <div className={PLUGIN_ROW_CONTROLS}>
                {stored && (
                  <Button
                    type="button"
                    variant="brandOutline"
                    size="sm"
                    onClick={() => onAdd(id)}
                    disabled={!!pending}
                    aria-label={`Add ${id}`}
                  >
                    {isPending ? <Spinner size="sm" /> : 'Add'}
                  </Button>
                )}
                <PluginStatusChip tone="warning">Requested</PluginStatusChip>
                <RowEndSlot />
              </div>
            </div>
            {!stored && (
              <code className="text-foreground-alt mt-1 block truncate font-mono text-xs select-all">
                spacewave space deploy --manifest-id {id}
              </code>
            )}
          </div>
        )
      })}
    </>
  )
}

interface InstalledPluginListProps {
  plugins: NonNullable<SpaceContentsState['plugins']>
  pending: string
  confirmingRemoveId: string
  background: Map<string, BackgroundChoice>
  approvalOf: PluginApprovals['stateOf']
  askingBackgroundId: string
  onRequestRemove: (pluginId: string) => void
  onCancelRemove: () => void
  onConfirmRemove: (pluginId: string) => void
  onAskBackground: (pluginId: string) => void
  onDismissBackground: () => void
  onAllowBackground: (pluginId: string) => void
  onDecide: (pluginId: string, root: string, state: PluginApprovalState) => void
}

// InstalledPluginList renders the installed plugins as rows of the plugins
// card: lifecycle state, the approval a build waits for, the background
// choice, and the removal confirmation in the row's place. It owns no mutation
// state.
function InstalledPluginList({
  plugins,
  pending,
  confirmingRemoveId,
  background,
  approvalOf,
  askingBackgroundId,
  onRequestRemove,
  onCancelRemove,
  onConfirmRemove,
  onAskBackground,
  onDismissBackground,
  onAllowBackground,
  onDecide,
}: InstalledPluginListProps) {
  return (
    <>
      {plugins.map((plugin) => {
        const id = plugin.pluginId ?? ''
        const meta = knownSpacePlugin(id)
        const desc = plugin.description || meta.description
        const approval = pendingApproval(plugin, approvalOf)
        const detail = plugin.detail ?? ''
        const confirming = confirmingRemoveId === id
        const isPending = pending === id
        const choice = background.get(id)

        if (confirming) {
          return (
            <div
              key={id}
              className="flex min-h-12 items-center justify-between gap-3 px-3.5 py-3"
            >
              <span className="text-destructive min-w-0 flex-1 truncate text-xs select-none">
                Remove {id}?
              </span>
              <div className="flex shrink-0 items-center gap-1.5">
                <Button
                  variant="destructive"
                  size="sm"
                  onClick={() => onConfirmRemove(id)}
                  disabled={isPending}
                >
                  {isPending ? <Spinner size="sm" /> : 'Confirm'}
                </Button>
                <Button
                  variant="ghost"
                  size="sm"
                  onClick={onCancelRemove}
                  disabled={isPending}
                >
                  Cancel
                </Button>
              </div>
            </div>
          )
        }

        if (askingBackgroundId === id && choice === 'unconfirmed') {
          return (
            <div
              key={id}
              className="flex min-h-12 items-center justify-between gap-3 px-3.5 py-3"
            >
              <span className="text-foreground min-w-0 flex-1 text-xs leading-relaxed select-none">
                {meta.name} can keep running while this Space is closed. Allow?
              </span>
              <div className="flex shrink-0 items-center gap-1.5">
                <Button
                  variant="brandOutline"
                  size="sm"
                  onClick={() => onAllowBackground(id)}
                  disabled={isPending}
                >
                  {isPending ? <Spinner size="sm" /> : 'Allow'}
                </Button>
                <Button
                  variant="ghost"
                  size="sm"
                  onClick={onDismissBackground}
                  disabled={isPending}
                >
                  Not now
                </Button>
              </div>
            </div>
          )
        }

        return (
          <div key={id} className="px-3.5 py-3">
            <div className={PLUGIN_ROW}>
              <div className={PLUGIN_ROW_TEXT}>
                <h3 className="text-foreground truncate text-xs font-medium">
                  {id}
                </h3>
                {desc && (
                  <p className="text-foreground-alt/60 mt-0.5 truncate text-xs">
                    {desc}
                  </p>
                )}
                {detail && (
                  <p className="text-foreground-alt/60 truncate text-xs">
                    {detail}
                  </p>
                )}
              </div>
              <div className={PLUGIN_ROW_CONTROLS}>
                {choice === 'unconfirmed' && (
                  <Button
                    variant="ghost"
                    size="sm"
                    onClick={() => onAskBackground(id)}
                    disabled={!!pending}
                  >
                    Allow background
                  </Button>
                )}
                {choice === 'running' && (
                  <span className="bg-foreground/5 text-foreground rounded-full px-2 py-0.5 text-xs select-none">
                    Background
                  </span>
                )}
                {choice === 'suspended' && (
                  <span className="bg-foreground/5 text-foreground-alt rounded-full px-2 py-0.5 text-xs select-none">
                    Suspended
                  </span>
                )}
                {plugin.account && (
                  <span
                    className="bg-foreground/5 text-foreground-alt rounded-full px-2 py-0.5 text-xs select-none"
                    title="Installed on your account for every Space. Remove it from the account plugin list."
                  >
                    Account
                  </span>
                )}
                {approval && !plugin.loaded ? (
                  <PluginStatusChip
                    tone={approval.refused ? 'waiting' : 'warning'}
                  >
                    {approval.refused ? 'Not allowed' : 'Needs approval'}
                  </PluginStatusChip>
                ) : (
                  <PluginLifecycleBadge plugin={plugin} />
                )}
                {plugin.account ? (
                  <RowEndSlot />
                ) : (
                  <button
                    type="button"
                    onClick={() => onRequestRemove(id)}
                    disabled={!!pending}
                    aria-label={`Remove ${id}`}
                    className={cn(
                      'text-foreground-alt/60 hover:text-destructive flex size-7 items-center justify-center rounded-md transition-colors',
                      'focus-visible:outline-brand focus-visible:outline-2',
                      !!pending && 'cursor-not-allowed opacity-50',
                    )}
                  >
                    <LuTrash2 aria-hidden className="size-3.5" />
                  </button>
                )}
              </div>
            </div>
            {approval && (
              <PluginApprovalPrompt
                pluginId={id}
                approval={approval}
                deciding={isPending}
                disabled={!!pending}
                onDecide={(state) => onDecide(id, approval.root, state)}
              />
            )}
          </div>
        )
      })}
    </>
  )
}

// PluginListStatus is the plugin list's line when it has no rows of its own:
// the wait for the first read, then the empty state once the read says none.
// It never says none are installed before the read ends.
function PluginListStatus({
  reading,
  empty,
}: {
  reading: boolean
  empty: boolean
}) {
  if (reading) {
    return (
      <p role="status" className="flex px-3.5 py-3 select-none">
        <LoadingInline label="Reading plugins" tone="subtle" />
      </p>
    )
  }
  if (!empty) return null
  return (
    <p className="text-foreground-alt/60 px-3.5 py-3 text-xs select-none">
      No plugins installed
    </p>
  )
}

// SpacePlugins is the Plugins section of the Space settings. The Add action
// beside the title opens a card for adding by manifest ID, from the catalog
// or from another Space. Under it one card lists the plugins the Space waits
// on and the installed ones, each with its lifecycle state, the approval a
// build waits for, its background choice and a remove that confirms in the row's place. Building a plugin
// from source sits below.
export function SpacePlugins() {
  const spaceResource = SpaceContext.useContext()
  const space = useResourceValue(spaceResource)
  const contentsResource = SpaceContentsContext.useContext()
  const contents = useResourceValue(contentsResource)
  const { spaceId } = SpaceContainerContext.useContext()
  const backgroundPlugins = useBackgroundPlugins()
  const approvals = usePluginApprovals()

  const contentsState = useWatchStateRpc(
    useCallback(
      (req: WatchSpaceContentsStateRequest, signal: AbortSignal) =>
        contents?.watchState(req, signal) ?? null,
      [contents],
    ),
    {},
    WatchSpaceContentsStateRequest.equals,
    SpaceContentsState.equals,
  )

  const plugins = contentsState?.plugins ?? []
  const installedIds = new Set(plugins.map((plugin) => plugin.pluginId ?? ''))
  const requestedIds = contentsState?.requestedPluginIds ?? []
  const available = contentsState?.availablePlugins ?? []
  const background = backgroundChoices(
    available,
    backgroundPlugins.entries,
    spaceId,
  )

  const [adding, setAdding] = useState(false)
  const [draftId, setDraftId] = useState('')
  // pending holds the plugin ID of an in-flight add/remove mutation so its row
  // and control disable while the RPC runs.
  const [pending, setPending] = useState('')
  // confirmingRemoveId holds the plugin ID whose remove row is showing the
  // inline confirm affordance.
  const [confirmingRemoveId, setConfirmingRemoveId] = useState('')
  // askingBackgroundId holds the plugin ID whose row asks whether it may keep
  // running while the Space is closed.
  const [askingBackgroundId, setAskingBackgroundId] = useState('')

  // handleAdd installs pluginId, first copying its builds from source when
  // the plugin comes from another Space.
  const handleAdd = useCallback(
    async (pluginId: string, source?: Space) => {
      if (!space || pending) return
      setPending(pluginId)
      try {
        if (source) await space.importSpacePlugin(source.id, pluginId)
        await space.addSpacePlugin(pluginId)
        setDraftId('')
        setAdding(false)
        if (background.get(pluginId) === 'unconfirmed') {
          setAskingBackgroundId(pluginId)
        }
      } catch (err) {
        toast.error('Failed to add plugin', { description: String(err) })
      } finally {
        setPending('')
      }
    },
    [space, pending, background],
  )

  const handleRemove = useCallback(
    async (pluginId: string) => {
      if (!space || pending) return
      setPending(pluginId)
      try {
        await space.removeSpacePlugin(pluginId)
        setConfirmingRemoveId('')
        const choice = background.get(pluginId)
        if (choice === 'running' || choice === 'suspended') {
          await backgroundPlugins.set(spaceId, pluginId, false, false)
        }
      } catch (err) {
        toast.error('Failed to remove plugin', { description: String(err) })
      } finally {
        setPending('')
      }
    },
    [space, pending, background, backgroundPlugins, spaceId],
  )

  const handleAllowBackground = useCallback(
    async (pluginId: string) => {
      if (pending) return
      setPending(pluginId)
      try {
        await backgroundPlugins.set(spaceId, pluginId, true, false)
        setAskingBackgroundId('')
      } catch (err) {
        toast.error('Failed to allow background', {
          description: String(err),
        })
      } finally {
        setPending('')
      }
    },
    [pending, backgroundPlugins, spaceId],
  )

  const handleDecide = useCallback(
    async (pluginId: string, root: string, state: PluginApprovalState) => {
      if (pending) return
      setPending(pluginId)
      try {
        await approvals.set(pluginId, root, state)
      } catch (err) {
        toast.error('Failed to save your decision', {
          description: String(err),
        })
      } finally {
        setPending('')
      }
    },
    [pending, approvals],
  )

  const trimmedDraft = draftId.trim()
  const draftValid = isValidSpacePluginId(trimmedDraft)
  const draftDuplicate = installedIds.has(trimmedDraft)
  const draftError =
    trimmedDraft.length === 0
      ? null
      : draftDuplicate
        ? 'Plugin already installed'
        : !draftValid
          ? 'Use a lowercase manifest ID (letters, digits, dashes)'
          : null
  const canSubmitDraft = draftValid && !draftDuplicate && !pending

  const suggestions = catalogSuggestions(available, installedIds)

  return (
    <SettingsSection
      title="Plugins"
      action={
        <DashboardButton
          icon={
            adding ? (
              <LuX aria-hidden className="size-3.5" />
            ) : (
              <LuPlus aria-hidden className="size-3.5" />
            )
          }
          onClick={() => {
            setAdding((open) => !open)
            setDraftId('')
          }}
          aria-label={adding ? 'Cancel adding plugin' : 'Add plugin'}
        >
          {adding ? 'Cancel' : 'Add'}
        </DashboardButton>
      }
    >
      <div className="space-y-3">
        {adding && (
          <SpacePluginAddPanel
            draftId={draftId}
            draftError={draftError}
            pending={pending}
            canSubmitDraft={canSubmitDraft}
            trimmedDraft={trimmedDraft}
            suggestions={suggestions}
            onDraftChange={setDraftId}
            onAdd={(pluginId) => void handleAdd(pluginId)}
          >
            <SpacePluginImport
              spaceId={spaceId}
              installedIds={installedIds}
              pending={pending}
              onImport={(source, pluginId) => void handleAdd(pluginId, source)}
            />
          </SpacePluginAddPanel>
        )}

        <SettingsCard>
          <RequestedPluginList
            requestedIds={requestedIds}
            availableIds={
              new Set(available.map((plugin) => plugin.pluginId ?? ''))
            }
            pending={pending}
            onAdd={(pluginId) => void handleAdd(pluginId)}
          />
          <PluginListStatus
            reading={!contentsState}
            empty={plugins.length === 0}
          />
          <InstalledPluginList
            plugins={plugins}
            pending={pending}
            confirmingRemoveId={confirmingRemoveId}
            background={background}
            approvalOf={approvals.stateOf}
            askingBackgroundId={askingBackgroundId}
            onRequestRemove={setConfirmingRemoveId}
            onCancelRemove={() => setConfirmingRemoveId('')}
            onConfirmRemove={(pluginId) => void handleRemove(pluginId)}
            onAskBackground={setAskingBackgroundId}
            onDismissBackground={() => setAskingBackgroundId('')}
            onAllowBackground={(pluginId) =>
              void handleAllowBackground(pluginId)
            }
            onDecide={(pluginId, root, state) =>
              void handleDecide(pluginId, root, state)
            }
          />
        </SettingsCard>

        <SpacePluginBuild space={space} />
      </div>
    </SettingsSection>
  )
}
