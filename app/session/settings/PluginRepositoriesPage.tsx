import { useCallback, useId, useState } from 'react'
import { LuGitBranch, LuPuzzle } from 'react-icons/lu'
import { resourceContent } from '@aptre/bldr-sdk/hooks/index.js'
import {
  useResource,
  type Resource,
} from '@aptre/bldr-sdk/hooks/useResource.js'
import { useStreamingResource } from '@aptre/bldr-sdk/hooks/useStreamingResource.js'

import {
  State,
  type Task,
} from '@go/github.com/s4wave/spacewave/forge/task/task.pb.js'
import { watchTask } from '@s4wave/sdk/forge/task.js'
import { Space } from '@s4wave/sdk/space/space.js'
import type { ValidatePluginRepositoryResponse } from '@s4wave/sdk/space/space.pb.js'
import type { IWorldState } from '@s4wave/sdk/world/world-state.js'
import { DeviceTypeID } from '@s4wave/sdk/device/device_typeid.pb.js'
import { CreateWizardObjectOp } from '@s4wave/sdk/world/wizard/wizard.pb.js'
import { CreateWizardObjectOpTypeID } from '@s4wave/sdk/world/wizard/wizard_typeid.pb.js'
import {
  SessionContext,
  useSessionNavigate,
} from '@s4wave/web/contexts/resource-contexts.js'
import { useWorldQuery } from '@s4wave/web/hooks/useWorldQuery.js'
import { useNavigate } from '@s4wave/web/router/router-context.js'
import { DashboardButton } from '@s4wave/web/ui/DashboardButton.js'
import { Input } from '@s4wave/web/ui/input.js'

import {
  readPluginRepositories,
  type PluginRepository,
} from './plugin-repositories.js'
import { PluginRepositorySheet } from './PluginRepositorySheet.js'
import {
  AddDeviceDefaultName,
  AddDeviceWizardTargetKeyPrefix,
  AddDeviceWizardTypeID,
} from '../../device/add-device-wizard.js'
import { buildWizardObjectKey } from '../../space/create-op-builders.js'
import { SpacePluginDevicePicker } from '../../space/SpacePluginDevicePicker.js'
import type { BuildDeviceChoice } from '../../space/space-plugin-devices.js'
import {
  SettingsCard,
  SettingsSection,
} from '@s4wave/web/ui/SettingsSection.js'

import { SettingsPage } from './SettingsPage.js'

// BUILD_MILLI_CPU specifies the one core a build asks its Worker for, and
// BUILD_MEMORY_BYTES specifies the 2 GiB of memory.
const BUILD_MILLI_CPU = 1000n
const BUILD_MEMORY_BYTES = 2n << 30n

/**
 * PluginRepositoriesPage adds GitHub repositories to the account's developer
 * Space, checks them for newer commits, and builds a reviewed commit. Each
 * fetch and build runs as a Forge Job on a Device of that Space. The list
 * re-reads its commits on each World revision.
 *
 * States: the Space loading; the Space failing to load (retry); no Device in
 * the Space (Add a Device opens the Space's Add Device wizard); Devices but
 * none able to build (Add a Device, or pick another in the picker); and ready.
 * A repository whose check found a newer commit offers Update, which checks
 * that commit out and opens its review.
 */
export function PluginRepositoriesPage() {
  const navigate = useNavigate()
  const devSpace = useDeveloperSpace()
  return (
    <SettingsPage
      icon={<LuPuzzle />}
      title="Plugins"
      description="Add app plugins from public GitHub repositories. Review each one before it builds on your Device."
      onBack={() => navigate({ path: '../../' })}
    >
      {devSpace.lookupFailure ? (
        <LoadFailure
          message={devSpace.lookupFailure.message}
          onRetry={devSpace.lookupFailure.retry}
        />
      ) : devSpace.needsSetup ? (
        <DeveloperSpaceSetup
          creating={devSpace.creating}
          error={devSpace.createError}
          onCreate={devSpace.createSpace}
        />
      ) : (
        <PluginRepositoriesContent
          spaceResource={devSpace.spaceResource}
          worldResource={devSpace.worldResource}
        />
      )}
    </SettingsPage>
  )
}

/** PluginRepositoriesContent renders the mounted Developer Space inventory. */
function PluginRepositoriesContent({
  spaceResource,
  worldResource,
}: Pick<
  ReturnType<typeof useDeveloperSpace>,
  'spaceResource' | 'worldResource'
>) {
  const space = spaceResource.value?.space
  const sharedObjectId = spaceResource.value?.sharedObjectId ?? ''
  const inventory = useWorldQuery(worldResource, readPluginRepositories, [])
  const inventoryContent = resourceContent(inventory)
  const devices = inventoryContent?.devices ?? noDevices
  const repositories = inventoryContent?.repositories ?? []

  // Fetch and build on the chosen Device, or the first build-capable one.
  const [deviceKey, setDeviceKey] = useState('')
  const device =
    devices.find((choice) => choice.key === deviceKey) ??
    devices.find((choice) => choice.buildCapable)
  const jobs = usePluginRepositoryJobs(space, worldResource, device)
  const canFetch = space != null && device != null && !jobs.busy

  // Open the Space's Add Device wizard, creating one when none is open.
  const addDevice = useAddDevice(
    worldResource.value,
    sharedObjectId,
    inventoryContent?.addDeviceWizards[0] ?? '',
  )

  // Review a repository's checked-out commit before building it.
  const review = usePluginRepositoryReview(space)
  const message = review.error || jobs.message
  const failed = spaceResource.error ? spaceResource : inventory
  const loading = !inventoryContent && !failed.error

  return (
    <>
      {failed.error && (
        <LoadFailure message={failed.error.message} onRetry={failed.retry} />
      )}
      <AddFromGitHub
        loading={loading}
        devices={inventoryContent ? devices : undefined}
        device={device}
        busy={jobs.busy}
        canFetch={canFetch}
        message={message}
        addDevice={addDevice}
        onDevice={setDeviceKey}
        onAdd={(repository) => void jobs.fetchRepository('add', repository)}
      />
      <RepositoriesSection
        repositories={repositories}
        disabled={!canFetch || review.pending}
        onCheck={(name) => void jobs.fetchRepository('check', name)}
        onReview={(name) => void review.open(name)}
        onUpdate={(repo) =>
          void review.open(repo.name, {
            from: repo.pinnedCommit,
            to: repo.fetchedCommit,
          })
        }
      />
      <ReviewSheet
        review={review}
        repositories={repositories}
        device={device?.label ?? ''}
        busy={!canFetch}
        onBuild={(reviewed) => void jobs.buildRepository(reviewed)}
      />
    </>
  )
}

/**
 * AddFromGitHub takes a repository to add, once the developer Space has a
 * Device that can fetch it. devices is undefined until the first read.
 */
function AddFromGitHub({
  loading,
  devices,
  device,
  busy,
  canFetch,
  message,
  addDevice,
  onDevice,
  onAdd,
}: {
  loading: boolean
  devices: BuildDeviceChoice[] | undefined
  device: BuildDeviceChoice | undefined
  busy: boolean
  canFetch: boolean
  message: string
  addDevice: ReturnType<typeof useAddDevice>
  onDevice: (key: string) => void
  onAdd: (repository: string) => void
}) {
  return (
    <SettingsSection title="Add from GitHub">
      <SettingsCard>
        <div className="space-y-3 px-3.5 py-3">
          {loading && (
            <p role="status" className="text-foreground-alt text-xs">
              Opening your Developer Space…
            </p>
          )}
          {devices && device == null && (
            <DeviceNeeded
              hasDevices={devices.length !== 0}
              addDevice={addDevice}
            />
          )}
          {devices && devices.length > 1 && (
            <SpacePluginDevicePicker
              label="Device"
              value={device?.key ?? ''}
              devices={devices}
              placeholder="Choose a Device"
              disabled={busy}
              onChange={onDevice}
            />
          )}
          {device != null && (
            <AddRepositoryForm disabled={!canFetch} busy={busy} onAdd={onAdd} />
          )}
          {message && (
            <p role="status" className="text-foreground-alt text-xs">
              {message}
            </p>
          )}
        </div>
      </SettingsCard>
    </SettingsSection>
  )
}

/** RepositoriesSection lists repositories tracked in the Developer Space. */
function RepositoriesSection({
  repositories,
  disabled,
  onCheck,
  onReview,
  onUpdate,
}: {
  repositories: PluginRepository[]
  disabled: boolean
  onCheck: (name: string) => void
  onReview: (name: string) => void
  onUpdate: (repo: PluginRepository) => void
}) {
  if (repositories.length === 0) return null
  return (
    <SettingsSection title="Repositories">
      <SettingsCard>
        <ul className="divide-foreground/6 divide-y">
          {repositories.map((repo) => (
            <PluginRepositoryRow
              key={repo.name}
              repository={repo}
              disabled={disabled}
              onCheck={() => onCheck(repo.name)}
              onReview={() => onReview(repo.name)}
              onUpdate={() => onUpdate(repo)}
            />
          ))}
        </ul>
      </SettingsCard>
    </SettingsSection>
  )
}

/** DeveloperSpaceSetup asks the user before creating their Developer Space. */
function DeveloperSpaceSetup({
  creating,
  error,
  onCreate,
}: {
  creating: boolean
  error: string
  onCreate: () => Promise<void>
}) {
  return (
    <SettingsSection title="Developer Space">
      <SettingsCard>
        <div className="space-y-3 px-3.5 py-3">
          <p className="text-foreground-alt text-xs leading-relaxed">
            Adding plugins from GitHub stores repositories and builds in a
            Developer Space on your account.
          </p>
          {error && (
            <p role="alert" className="text-destructive text-xs">
              {error}
            </p>
          )}
          <DashboardButton
            icon={null}
            disabled={creating}
            onClick={() => void onCreate()}
          >
            {creating ? 'Creating Developer Space…' : 'Create Developer Space'}
          </DashboardButton>
        </div>
      </SettingsCard>
    </SettingsSection>
  )
}

/** LoadFailure reports a failed load of the developer Space with a retry. */
function LoadFailure({
  message,
  onRetry,
}: {
  message: string
  onRetry: () => void
}) {
  return (
    <div role="alert" className="flex items-center gap-3">
      <p className="text-destructive min-w-0 flex-1 text-xs">
        Could not open your Developer Space: {message}
      </p>
      <DashboardButton icon={null} onClick={onRetry}>
        Retry
      </DashboardButton>
    </div>
  )
}

/**
 * DeviceNeeded explains that a Device fetches and builds repositories, and
 * opens the Add Device wizard when the developer Space has none that can.
 */
function DeviceNeeded({
  hasDevices,
  addDevice,
}: {
  hasDevices: boolean
  addDevice: ReturnType<typeof useAddDevice>
}) {
  return (
    <>
      <div className="flex items-center gap-3">
        <p className="text-foreground-alt min-w-0 flex-1 text-xs">
          {hasDevices
            ? 'None of the Devices in your Developer Space can build right now. Open Spacewave on one of them, or add another Device.'
            : 'A Device downloads and builds each repository. Add your computer running the Spacewave desktop app or command line to your Developer Space.'}
        </p>
        <DashboardButton
          variant="primary"
          icon={null}
          disabled={addDevice.opening}
          onClick={() => void addDevice.open()}
        >
          {addDevice.opening ? 'Opening…' : 'Add a Device'}
        </DashboardButton>
      </div>
      {addDevice.error && (
        <p role="alert" className="text-destructive text-xs">
          {addDevice.error}
        </p>
      )}
    </>
  )
}

// noDevices is the stable empty Device list before the first read.
const noDevices: BuildDeviceChoice[] = []

/**
 * useAddDevice opens the developer Space's Add Device wizard, the same object
 * the Space's Computers dashboard opens, creating it when none exists.
 */
function useAddDevice(
  world: IWorldState | null | undefined,
  sharedObjectId: string,
  openWizardKey: string,
) {
  const navigateSession = useSessionNavigate()
  const [opening, setOpening] = useState(false)
  const [error, setError] = useState('')
  const open = useCallback(async () => {
    if (!world || !sharedObjectId) return
    setOpening(true)
    setError('')
    try {
      let wizardKey = openWizardKey
      if (!wizardKey) {
        wizardKey = await buildWizardObjectKey(world, AddDeviceDefaultName)
        const opData = CreateWizardObjectOp.toBinary({
          objectKey: wizardKey,
          wizardTypeId: AddDeviceWizardTypeID,
          targetTypeId: DeviceTypeID,
          targetKeyPrefix: AddDeviceWizardTargetKeyPrefix,
          name: AddDeviceDefaultName,
          timestamp: new Date(),
        })
        await world.applyWorldOp(CreateWizardObjectOpTypeID, opData, '')
      }
      navigateSession({ path: `so/${sharedObjectId}/-/${wizardKey}` })
    } catch (cause) {
      const reason = cause instanceof Error ? cause.message : String(cause)
      setError(`Could not open Add Device: ${reason}. Try again.`)
    } finally {
      setOpening(false)
    }
  }, [world, sharedObjectId, openWizardKey, navigateSession])
  return { opening, error, open }
}

/**
 * useDeveloperSpace follows the developer Space recorded in the account
 * settings, and creates one only when createSpace is invoked. The page offers
 * setup only once both reads show there is none: no Space is recorded, or the
 * recorded one is gone from the account's Spaces.
 */
function useDeveloperSpace() {
  const sessionResource = SessionContext.useContext()
  const recorded = useStreamingResource(
    sessionResource,
    (session, signal) => session.watchDeveloperSpace(signal),
    [],
    { reconnect: true },
  )
  const spaces = useStreamingResource(
    sessionResource,
    (session, signal) => session.watchResourcesList({}, signal),
    [],
    { reconnect: true },
  )
  const [createdId, setCreatedId] = useState('')
  const [creating, setCreating] = useState(false)
  const [createError, setCreateError] = useState('')

  // Use the recorded Space while the account still lists it.
  const recordedContent = resourceContent(recorded)
  const spacesContent = resourceContent(spaces)
  const recordedId = recordedContent?.developerSpaceId ?? ''
  const listed = spacesContent?.spacesList?.some(
    (entry) => entry.entry?.ref?.providerResourceRef?.id === recordedId,
  )
  const existingId = createdId || (recordedId && listed ? recordedId : '')

  // A failed read leaves it unknown whether the account has the Space.
  const failed = recorded.error ? recorded : spaces
  const lookupFailure =
    !existingId && failed.error
      ? { message: failed.error.message, retry: failed.retry }
      : null
  const needsSetup =
    !existingId &&
    !lookupFailure &&
    recordedContent != null &&
    spacesContent != null

  const createSpace = useCallback(async () => {
    const session = sessionResource.value
    if (!session || creating) return
    setCreating(true)
    setCreateError('')
    try {
      const { sharedObjectId } = await session.ensureDeveloperSpace()
      if (sharedObjectId) setCreatedId(sharedObjectId)
    } catch (err) {
      setCreateError(
        err instanceof Error ? err.message : 'Could not create Developer Space',
      )
    } finally {
      setCreating(false)
    }
  }, [sessionResource.value, creating])

  const spaceResource = useResource(
    sessionResource,
    async (session, signal, cleanup) => {
      if (!session || !existingId) return null
      const so = cleanup(
        await session.mountSharedObject({ sharedObjectId: existingId }, signal),
      )
      const body = cleanup(await so.mountSharedObjectBody({}, signal))
      const space = cleanup(new Space(body.resourceRef.createRef(body.id)))
      return { space, sharedObjectId: existingId }
    },
    [existingId],
  )
  const worldResource = useResource(
    spaceResource,
    async (developer, signal, cleanup) =>
      developer
        ? cleanup(await developer.space.accessWorldState(true, signal))
        : null,
    [],
  )
  return {
    lookupFailure,
    spaceResource,
    worldResource,
    needsSetup,
    creating,
    createError,
    createSpace,
  }
}

/**
 * ReviewSheet opens the review sheet for the reviewed repository and marks the
 * review stale once the repository's pinned commit moves.
 */
function ReviewSheet({
  review,
  repositories,
  device,
  busy,
  onBuild,
}: {
  review: ReturnType<typeof usePluginRepositoryReview>
  repositories: PluginRepository[]
  device: string
  busy: boolean
  onBuild: (review: Review) => void
}) {
  const reviewed = review.value
  if (!reviewed) return null
  const pinned = repositories.find((repo) => repo.name === reviewed.repository)

  return (
    <PluginRepositorySheet
      repository={reviewed.repository}
      review={reviewed.response}
      device={device}
      stale={
        pinned != null &&
        pinned.pinnedCommit !== reviewed.response.commit &&
        pinned.pinnedCommit !== reviewed.replaced
      }
      busy={busy}
      onConfirm={() => {
        onBuild(reviewed)
        review.close()
      }}
      onClose={review.close}
    />
  )
}

// Review is a repository's validated checked-out commit.
interface Review {
  repository: string
  response: ValidatePluginRepositoryResponse
  // replaced is the commit an update moved the repository off. The listing
  // shows it until its next read, so it does not mark the review stale.
  replaced?: string
}

/** usePluginRepositoryReview validates a repository for the review sheet. */
function usePluginRepositoryReview(space: Space | null | undefined) {
  const [value, setValue] = useState<Review | null>(null)
  const [pending, setPending] = useState(false)
  const [error, setError] = useState('')

  // Validate the checked-out commit and open the sheet with the result. With
  // a fetched commit, first check it out, so the sheet reviews the update.
  const open = useCallback(
    async (repository: string, update?: { from: string; to: string }) => {
      if (!space) return
      setPending(true)
      setError('')
      try {
        if (update) {
          await space.updatePluginRepository({ repository, commit: update.to })
        }
        const response = await space.validatePluginRepository({ repository })
        setValue({ repository, response, replaced: update?.from })
      } catch (cause) {
        const message = cause instanceof Error ? cause.message : String(cause)
        setError(
          update ? `Could not update ${repository}: ${message}` : message,
        )
      } finally {
        setPending(false)
      }
    },
    [space],
  )
  const close = useCallback(() => setValue(null), [])

  return { value, pending, error, open, close }
}

// Submitted is the queued Jobs' Tasks the page watches, in order.
interface Submitted {
  // action is a first add, a check for a newer commit, or a build.
  action: 'add' | 'check' | 'build'
  repository: string
  taskKeys: string[]
}

// WatchedTask is the newest state of one submitted Task.
interface WatchedTask {
  task: Task
  last: boolean
}

/**
 * usePluginRepositoryJobs queues a clone, a fetch of the newest commit, or the
 * builds of a reviewed commit, and watches their Tasks until they complete.
 */
function usePluginRepositoryJobs(
  space: Space | null | undefined,
  worldResource: Resource<IWorldState>,
  device: BuildDeviceChoice | undefined,
) {
  const deviceKey = device?.key ?? ''
  // Watch the submitted Tasks in order until one fails or all complete.
  const [submitted, setSubmitted] = useState<Submitted | null>(null)
  const [pending, setPending] = useState(false)
  const [error, setError] = useState('')
  const status = useStreamingResource(
    worldResource,
    async function* (world, signal) {
      if (submitted) yield* watchTasks(world, submitted.taskKeys, signal)
    },
    [submitted],
  )
  const watched = status.loading ? undefined : status.value
  const complete = watched?.task.taskState === State.TaskState_COMPLETE
  const failError = complete ? watched?.task.result?.failError : undefined
  const running =
    submitted != null && !(complete && (watched?.last || failError))

  // Queue Jobs through submit. The Task watch above reports their progress.
  const submit = useCallback(
    async (
      action: Submitted['action'],
      repository: string,
      queue: (space: Space) => Promise<string[]>,
    ) => {
      if (!space) return
      setPending(true)
      setError('')
      try {
        setSubmitted({ action, repository, taskKeys: await queue(space) })
      } catch (cause) {
        setError(cause instanceof Error ? cause.message : String(cause))
      } finally {
        setPending(false)
      }
    },
    [space],
  )

  // Fetch the repository's newest commit, or clone it on first add.
  const fetchRepository = useCallback(
    (action: 'add' | 'check', repository: string) =>
      submit(action, repository, async (space) => {
        const response = await space.fetchPluginRepository({
          repository,
          deviceKey,
        })
        return [response.taskKey ?? '']
      }),
    [submit, deviceKey],
  )

  // Build each plugin of the reviewed commit.
  const buildRepository = useCallback(
    ({ repository, response }: Review) =>
      submit('build', repository, (space) =>
        Promise.all(
          (response.validation?.plugins ?? []).map(async (plugin) => {
            const build = await space.buildSpacePlugin({
              sourceKey: response.sourceKey,
              commit: response.commit,
              manifestId: plugin.manifestId,
              deviceKey,
              milliCpu: BUILD_MILLI_CPU,
              memoryBytes: BUILD_MEMORY_BYTES,
            })
            return build.taskKey ?? ''
          }),
        ),
      ),
    [submit, deviceKey],
  )

  return {
    busy: pending || running,
    message:
      error ||
      jobMessage(
        submitted,
        device?.label ?? '',
        running,
        failError,
        complete && !running,
      ),
    fetchRepository,
    buildRepository,
  }
}

/** watchTasks follows each Task to completion and stops at a failure. */
async function* watchTasks(
  world: IWorldState,
  taskKeys: string[],
  signal: AbortSignal,
): AsyncGenerator<WatchedTask> {
  for (const [index, key] of taskKeys.entries()) {
    const last = index === taskKeys.length - 1
    let task: Task | undefined
    for await (task of watchTask(world, key, signal)) yield { task, last }
    if (task?.result?.failError) return
  }
}

/**
 * jobMessage describes the submitted Jobs' progress, or their result and the
 * step that follows it.
 */
function jobMessage(
  submitted: Submitted | null,
  deviceLabel: string,
  running: boolean,
  failError: string | undefined,
  succeeded: boolean,
): string {
  // Prefer progress over a stale result while a Task runs.
  if (!submitted) return ''
  const { action, repository } = submitted
  const on = deviceLabel ? ` on ${deviceLabel}` : ''
  if (running) {
    if (action === 'add') return `Downloading ${repository}${on}…`
    if (action === 'check') return `Checking ${repository} for updates${on}…`
    return `Building ${repository}${on}…`
  }
  if (failError) {
    if (action === 'build') return `Could not build ${repository}: ${failError}`
    return `Could not download ${repository}: ${failError}`
  }
  if (!succeeded) return ''
  if (action === 'add')
    return `Added ${repository}. Review it below to build its plugins.`
  if (action === 'check') return `Checked ${repository} for updates.`
  return `Built ${repository} into your Developer Space.`
}

/** AddRepositoryForm takes the owner/repo of a repository to add. */
function AddRepositoryForm({
  disabled,
  busy,
  onAdd,
}: {
  disabled: boolean
  busy: boolean
  onAdd: (repository: string) => void
}) {
  const id = useId()
  const [repository, setRepository] = useState('')
  const trimmed = repository.trim()

  return (
    <form
      onSubmit={(event) => {
        event.preventDefault()
        if (!disabled && trimmed !== '') onAdd(trimmed)
      }}
    >
      <label htmlFor={id} className="sr-only">
        Repository
      </label>
      <div className="flex items-center gap-2">
        <Input
          id={id}
          value={repository}
          onChange={(event) => setRepository(event.target.value)}
          placeholder="owner/repo or GitHub URL"
          disabled={busy}
        />
        <DashboardButton
          type="submit"
          variant="primary"
          icon={null}
          disabled={disabled || trimmed === ''}
        >
          Add
        </DashboardButton>
      </div>
    </form>
  )
}

/** shortCommit abbreviates a commit hash for display. */
function shortCommit(hash: string): string {
  return hash.slice(0, 7)
}

/**
 * PluginRepositoryRow shows one repository's pinned and fetched commits, and
 * offers a review of the pinned commit before building the commit. When a
 * check found a newer commit, Update moves the pin to it and opens its review.
 * Update sits inside the permanent actions so they keep their place.
 */
function PluginRepositoryRow({
  repository,
  disabled,
  onCheck,
  onReview,
  onUpdate,
}: {
  repository: PluginRepository
  disabled: boolean
  onCheck: () => void
  onReview: () => void
  onUpdate: () => void
}) {
  const { name, pinnedCommit, fetchedCommit } = repository
  const update = fetchedCommit !== '' && fetchedCommit !== pinnedCommit
  // Lead with the state, since a narrow row truncates the line's end.
  const pinned = shortCommit(pinnedCommit)
  const status = update ? 'Update available' : `Up to date · ${pinned}`
  const detail = update
    ? `Pinned at ${pinned}. GitHub has ${shortCommit(fetchedCommit)}.`
    : `Pinned at ${pinned}.`

  return (
    <li className="flex items-center gap-3 px-3.5 py-3">
      <LuGitBranch
        aria-hidden="true"
        className="text-foreground-alt size-4 shrink-0"
      />
      <div className="min-w-0 flex-1">
        <p className="text-foreground truncate text-xs font-medium">{name}</p>
        <p className="text-foreground-alt/70 truncate text-xs" title={detail}>
          {status}
        </p>
      </div>
      {update && (
        <DashboardButton
          variant="primary"
          icon={null}
          disabled={disabled}
          onClick={onUpdate}
        >
          Update
        </DashboardButton>
      )}
      <DashboardButton icon={null} disabled={disabled} onClick={onCheck}>
        Check for updates
      </DashboardButton>
      <DashboardButton icon={null} disabled={disabled} onClick={onReview}>
        Review
      </DashboardButton>
    </li>
  )
}
