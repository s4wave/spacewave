import { useState } from 'react'
import { LuRefreshCw, LuRotateCcw } from 'react-icons/lu'

import {
  SourceSlot,
  type InspectWorkspaceSourcesResponse,
  type PackageSummary,
  type PreviewProviderChangeResponse,
} from '@go/github.com/s4wave/spacewave/os/sources/service/service.pb.js'
import {
  KernelConfigMode,
  SystemSourceProviderKind as Kind,
  type PinnedSpaceInput,
  type ProviderSourceSelection,
} from '@go/github.com/s4wave/spacewave/os/workspace/workspace.pb.js'
import { FactList, FactRow } from '@s4wave/web/ui/FactList.js'

import type { Listing, PinOption, SourceOption } from './project-sources.js'
import { PinField, SourceField } from './ProjectImport.js'
import { fieldClass, pressClass } from './setup-styles.js'
import {
  blockingErrors,
  canApply,
  providerKinds,
  providerLabel,
  rootOnly,
  slotLabel,
  slotName,
  type ProviderChange,
} from './sources-model.js'
import type { SystemSourcesSession } from './useSystemSources.js'

/** PinnedChoice is one pinned Space input being picked: its source and versions. */
interface PinnedChoice {
  source?: SourceOption
  onSource: (s: SourceOption | undefined) => void
  pins: Listing<PinOption>
}

/** SourcePicker lists this Space's sources for a provider's snapshot and keyring. */
interface SourcePicker {
  sources: Listing<SourceOption>
  snapshot: PinnedChoice
  keyring: PinnedChoice
}

/** SystemSourcesProps draws a Spacewave OS Config's provider slots. */
export interface SystemSourcesProps {
  session: SystemSourcesSession
  board: string
  // savedRevision fences every change; dirty holds changes off while the
  // draft has unsaved edits, since Apply saves the OS Config itself.
  savedRevision: bigint
  dirty: boolean
  writer: boolean
  // switchToSource is the pinned SkiffOS source a prebuilt kernel can be
  // replaced by, when the OS Config has one.
  switchToSource?: PinnedSpaceInput
  // editing is the slot whose change form is open; the owner reads the
  // Space's sources only while one is.
  editing?: SourceSlot
  onEditing: (slot: SourceSlot | undefined) => void
  picker: SourcePicker
}

/**
 * SystemSources shows and changes the providers of a Spacewave OS Config:
 * the pinned board adapter, and the base root and the kernel, which each
 * come from SkiffOS, Buildroot, Debian, Gentoo or Arch Linux on their own.
 * Every change is previewed by the sources service first and saved only
 * from a preview with no blocking error, fenced on the saved revision; a
 * replaced provider's settings stay as a draft that can be restored.
 */
export function SystemSources(p: SystemSourcesProps) {
  const { inspect } = p.session
  if (inspect.state === 'off') return null
  return (
    <section
      aria-label="System sources"
      className="flex flex-col gap-2 [&_p]:max-w-prose"
    >
      <h3 className="text-foreground-alt font-medium">System sources</h3>
      {inspect.state === 'loaded' ? (
        <LoadedSources {...p} inspect={inspect.value} />
      ) : (
        <InspectStatus inspect={inspect} />
      )}
    </section>
  )
}

// LoadedSources draws the inspected providers and the open change.
function LoadedSources(
  p: SystemSourcesProps & { inspect: InspectWorkspaceSourcesResponse },
) {
  const { model, dispatch } = p.session
  const v = p.inspect
  const change = model.change
  const canChange = p.writer && !p.dirty && !change && p.editing === undefined
  const editing = p.editing

  // propose previews one candidate for a slot.
  function propose(
    slot: SourceSlot,
    candidate: ProviderSourceSelection,
    restore: boolean,
  ) {
    p.onEditing(undefined)
    dispatch({
      type: 'proposed',
      slot,
      candidate,
      restore,
      revision: p.savedRevision,
    })
  }

  return (
    <>
      <ProviderFacts inspect={v} board={p.board} />
      <KernelNotice
        inspect={v}
        writer={p.writer}
        canSwitch={canChange && !!p.switchToSource}
        onSwitch={() =>
          p.switchToSource &&
          propose(SourceSlot.KERNEL, sourceKernel(p.switchToSource), false)
        }
      />
      <DraftNotice writer={p.writer} dirty={p.dirty} />
      {model.applied && !change && (
        <p role="status" className="text-foreground-alt">
          Provider saved at revision{' '}
          {String(model.applied.workspaceRevision ?? 0n)}.
        </p>
      )}
      {p.writer && <SlotPresses disabled={!canChange} onChange={p.onEditing} />}
      <PreservedDrafts
        inspect={v}
        writer={p.writer}
        canRestore={canChange}
        onRestore={(slot, selection) => propose(slot, selection, true)}
      />
      {p.writer && editing !== undefined && !change && (
        <ProviderForm
          slot={editing}
          current={editing === SourceSlot.KERNEL ? v.kernel : v.baseRoot}
          picker={p.picker}
          onPreview={(candidate) => propose(editing, candidate, false)}
          onCancel={() => p.onEditing(undefined)}
        />
      )}
      {change && (
        <ChangePanel
          change={change}
          dirty={p.dirty}
          writer={p.writer}
          dispatch={dispatch}
        />
      )}
    </>
  )
}

// DraftNotice says why a writer cannot change a provider over unsaved edits.
function DraftNotice(props: { writer: boolean; dirty: boolean }) {
  if (!props.writer || !props.dirty) return null
  return (
    <p className="text-foreground-alt">
      Save or discard this draft before changing a provider; Apply saves the OS
      Config.
    </p>
  )
}

// sourceKernel is a SkiffOS kernel built from source at a pinned input.
function sourceKernel(input: PinnedSpaceInput): ProviderSourceSelection {
  return {
    provider: Kind.SKIFFOS,
    snapshotInput: input,
    kernelConfigMode: KernelConfigMode.SOURCE_KCONFIG,
  }
}

// ProviderFacts states the board adapter, each slot's provider, the target
// and the service's compatibility findings.
function ProviderFacts(props: {
  inspect: InspectWorkspaceSourcesResponse
  board: string
}) {
  const v = props.inspect
  return (
    <>
      <FactList dense>
        <FactRow
          label="Board adapter"
          value={`${providerLabel(v.boardAdapterProvider || Kind.SKIFFOS)}, pinned`}
          kind="text"
          sub={props.board || undefined}
        />
        <FactRow
          label="Base root"
          value={selectionText(v.baseRoot)}
          kind="text"
          sub={pinText(v.baseRoot)}
        />
        <FactRow
          label="Kernel and modules"
          value={selectionText(v.kernel)}
          kind="text"
          sub={kernelModeText(v.kernelConfigMode)}
        />
        <FactRow label="Target" value={targetText(v)} kind="text" />
      </FactList>
      <p className="text-foreground-alt">
        The board adapter owns the bootloader, firmware, device trees and
        initramfs. Debian, Gentoo and Arch Linux supply only a root, so they
        cannot be the board adapter.
      </p>
      {(v.compatibilityIssues ?? []).map((issue) => (
        <p key={issue} role="alert" className="text-warning">
          {issue}
        </p>
      ))}
    </>
  )
}

// SlotPresses opens the change form of the base root or the kernel.
function SlotPresses(props: {
  disabled: boolean
  onChange: (slot: SourceSlot) => void
}) {
  return (
    <div className="flex flex-wrap gap-2">
      {[SourceSlot.BASE_ROOT, SourceSlot.KERNEL].map((slot) => (
        <button
          key={slot}
          type="button"
          disabled={props.disabled}
          onClick={() => props.onChange(slot)}
          className={pressClass}
        >
          Change {slotLabel(slot).toLowerCase()}
        </button>
      ))}
    </div>
  )
}

// InspectStatus says why the providers are not shown yet.
function InspectStatus(props: {
  inspect: Exclude<SystemSourcesSession['inspect'], { state: 'off' | 'loaded' }>
}) {
  const s = props.inspect
  if (s.state === 'loading')
    return (
      <p role="status" className="text-foreground-alt">
        Reading the providers…
      </p>
    )
  if (s.state === 'missing')
    return (
      <p className="text-foreground-alt">
        No Space is connected, so the providers cannot be read or changed.
      </p>
    )
  return (
    <p
      role="alert"
      className={
        s.problem.kind === 'unavailable'
          ? 'text-foreground-alt'
          : 'text-destructive flex flex-wrap items-center gap-2'
      }
    >
      <span>{s.problem.text}</span>
      {s.retry && s.problem.kind !== 'unavailable' && (
        <button type="button" onClick={s.retry} className={pressClass}>
          <LuRefreshCw aria-hidden />
          Try again
        </button>
      )}
    </p>
  )
}

// KernelNotice explains a prebuilt kernel, whose options cannot be edited,
// and offers to build the kernel from source instead.
function KernelNotice(props: {
  inspect: InspectWorkspaceSourcesResponse
  // writer is false for a person who may only read: no switch shows.
  writer: boolean
  canSwitch: boolean
  onSwitch: () => void
}) {
  const v = props.inspect
  if (v.showLinuxKconfig ?? false) return null
  const mode = v.kernelConfigMode
  const offer = v.offerSwitchToSourceKernel ?? false
  if (
    !offer &&
    mode !== KernelConfigMode.PREBUILT_PUBLISHED_CONFIG &&
    mode !== KernelConfigMode.PREBUILT_OPAQUE
  )
    return null
  return (
    <div className="flex flex-col gap-1">
      <p className="text-foreground-alt">
        {mode === KernelConfigMode.PREBUILT_OPAQUE
          ? 'This kernel is prebuilt and publishes no config, so its Linux options cannot be read or edited.'
          : 'This kernel is prebuilt with a published config, so its Linux options are read only and the Linux kernel view is hidden.'}
      </p>
      {offer && props.writer && (
        <button
          type="button"
          disabled={!props.canSwitch}
          onClick={props.onSwitch}
          className={`${pressClass} self-start`}
        >
          Switch kernel to source build (SkiffOS/Buildroot)
        </button>
      )}
    </div>
  )
}

// PreservedDrafts lists the settings of replaced providers, each of which
// can be restored without loss.
function PreservedDrafts(props: {
  inspect: InspectWorkspaceSourcesResponse
  // writer is false for a person who may only read: no Restore shows.
  writer: boolean
  canRestore: boolean
  onRestore: (slot: SourceSlot, selection: ProviderSourceSelection) => void
}) {
  const drafts = props.inspect.preservedDrafts ?? []
  if (drafts.length === 0) return null
  return (
    <div className="flex flex-col gap-1">
      <h4 className="text-foreground-alt">Kept drafts</h4>
      <ul aria-label="Kept provider drafts" className="flex flex-col">
        {drafts.map((d) => {
          const slot =
            d.slot === slotName(SourceSlot.KERNEL)
              ? SourceSlot.KERNEL
              : SourceSlot.BASE_ROOT
          const name = `${slotLabel(slot)}: ${providerLabel(d.selection?.provider)}`
          return (
            <li
              key={`${d.slot}:${d.selection?.provider ?? 0}`}
              className="border-foreground/6 min-h-viewer-row flex items-center justify-between gap-2 border-b last:border-b-0"
            >
              <span className="min-w-0 truncate">
                {name}
                <span className="text-foreground-alt">
                  {' '}
                  {savedText(d.savedAtUnix)}
                </span>
              </span>
              {props.writer && (
                <button
                  type="button"
                  aria-label={`Restore ${name}`}
                  disabled={!props.canRestore || !d.selection}
                  onClick={() =>
                    d.selection && props.onRestore(slot, d.selection)
                  }
                  className={pressClass}
                >
                  <LuRotateCcw aria-hidden />
                  Restore
                </button>
              )}
            </li>
          )
        })}
      </ul>
    </div>
  )
}

// ProviderForm picks a provider for one slot and its pinned inputs: the
// snapshot that holds its packages or source tree and, for a distribution,
// the keyring that signs it.
function ProviderForm(props: {
  slot: SourceSlot
  current?: ProviderSourceSelection
  picker: SourcePicker
  onPreview: (candidate: ProviderSourceSelection) => void
  onCancel: () => void
}) {
  const [provider, setProvider] = useState<Kind>(
    props.current?.provider || Kind.SKIFFOS,
  )
  const [snapshotPin, setSnapshotPin] = useState('')
  const [keyringPin, setKeyringPin] = useState('')
  const [suite, setSuite] = useState(props.current?.suite ?? '')
  const [packages, setPackages] = useState('')
  const { sources, snapshot, keyring } = props.picker
  const distro = rootOnly(provider)
  const snap = chosenPin(snapshot.pins, snapshotPin)
  const key = chosenPin(keyring.pins, keyringPin)
  const ready =
    !!snapshot.source && !!snap && (!distro || (!!keyring.source && !!key))

  // preview asks for the candidate the form describes.
  function preview() {
    if (!ready || !snapshot.source) return
    const requested = packages
      .split(/[\s,]+/)
      .map((s) => s.trim())
      .filter(Boolean)
    props.onPreview({
      provider,
      snapshotInput: { objectKey: snapshot.source.key, pin: snap },
      keyringInput:
        distro && keyring.source
          ? { objectKey: keyring.source.key, pin: key }
          : undefined,
      suite: suite.trim() || undefined,
      requestedPackages: requested.length ? requested : undefined,
    })
  }

  return (
    <form
      aria-label={`Change ${slotLabel(props.slot).toLowerCase()}`}
      className="border-foreground/10 flex flex-col gap-3 rounded border p-2"
      onSubmit={(e) => {
        e.preventDefault()
        preview()
      }}
    >
      <h4 className="font-medium">
        Change {slotLabel(props.slot).toLowerCase()}
      </h4>
      <label className="flex flex-col gap-1">
        <span className="text-foreground-alt">Provider</span>
        <select
          aria-label="Provider"
          value={provider}
          onChange={(e) => {
            // The suite and packages belong to the provider they were typed for.
            const next = Number(e.target.value) as Kind
            setProvider(next)
            setSuite(
              next === props.current?.provider
                ? (props.current.suite ?? '')
                : '',
            )
            setPackages('')
          }}
          className={fieldClass}
        >
          {providerKinds.map((k) => (
            <option key={k} value={k}>
              {providerLabel(k)}
            </option>
          ))}
        </select>
      </label>
      <SourceField
        label="Snapshot"
        sources={sources}
        source={snapshot.source}
        onSource={(s) => {
          setSnapshotPin('')
          snapshot.onSource(s)
        }}
        empty="This Space has no repository or folder to read a provider from. Add the source tree or package snapshot to this Space, then choose it here."
      />
      {snapshot.source && (
        <PinField
          label="Snapshot version"
          pins={snapshot.pins}
          value={snap}
          onChange={setSnapshotPin}
        />
      )}
      {distro && (
        <>
          <SourceField
            label="Keyring"
            sources={sources}
            source={keyring.source}
            onSource={(s) => {
              setKeyringPin('')
              keyring.onSource(s)
            }}
            empty="This Space has no folder holding a signing keyring. Add the distribution's keyring to this Space, then choose it here."
          />
          {keyring.source && (
            <PinField
              label="Keyring version"
              pins={keyring.pins}
              value={key}
              onChange={setKeyringPin}
            />
          )}
          <TextInput
            label="Suite"
            value={suite}
            onChange={setSuite}
            placeholder={provider === Kind.DEBIAN ? 'bookworm' : 'core'}
          />
          <TextInput
            label="Packages"
            value={packages}
            onChange={setPackages}
            placeholder="openssh-server, curl"
          />
        </>
      )}
      <div className="flex flex-wrap gap-2">
        <button type="submit" disabled={!ready} className={pressClass}>
          Preview change
        </button>
        <button type="button" onClick={props.onCancel} className={pressClass}>
          Cancel
        </button>
      </div>
    </form>
  )
}

// TextInput is one labeled text field.
function TextInput(props: {
  label: string
  value: string
  onChange: (v: string) => void
  placeholder: string
}) {
  return (
    <label className="flex flex-col gap-1">
      <span className="text-foreground-alt">{props.label}</span>
      <input
        type="text"
        aria-label={props.label}
        value={props.value}
        onChange={(e) => props.onChange(e.target.value)}
        placeholder={props.placeholder}
        className={fieldClass}
      />
    </label>
  )
}

// ChangePanel shows one provider change from its preview to its save.
function ChangePanel(props: {
  change: ProviderChange
  dirty: boolean
  // writer is false once the person may only read the Space: the change
  // stays in view with no press that could save it.
  writer: boolean
  dispatch: SystemSourcesSession['dispatch']
}) {
  const { change, dispatch } = props
  const s = change.step
  const blocked = blockingErrors(change)
  const preview =
    s.kind === 'previewed' || s.kind === 'applying' || s.kind === 'applyFailed'
      ? s.preview
      : undefined
  const title = `${slotLabel(change.slot)}: ${providerLabel(preview?.previousProvider)} to ${providerLabel(change.candidate.provider)}`
  return (
    <section
      aria-label="Provider change"
      className="border-foreground/10 flex flex-col gap-2 rounded border p-2"
    >
      <h4 className="font-medium">
        {change.restore ? 'Restore kept draft. ' : ''}
        {preview
          ? title
          : `${slotLabel(change.slot)}: ${providerLabel(change.candidate.provider)}`}
      </h4>
      {s.kind === 'previewing' && (
        <p role="status" className="text-foreground-alt">
          Previewing on a Worker…
        </p>
      )}
      {s.kind === 'previewFailed' && (
        <p role="alert" className="text-destructive">
          {s.problem.text}
        </p>
      )}
      {s.kind === 'stale' && (
        <p role="alert" className="text-warning">
          The OS Config was saved again since this preview. Preview again before
          you apply it.
        </p>
      )}
      {preview && <PreviewFacts preview={preview} />}
      {blocked.map((b) => (
        <p key={b} role="alert" className="text-destructive">
          {b}
        </p>
      ))}
      {s.kind === 'applyFailed' && (
        <p role="alert" className="text-destructive">
          Not saved: {s.problem.text}
        </p>
      )}
      {!props.writer && (
        <p className="text-foreground-alt">
          You can read this Space but not change it, so this change cannot be
          saved.
        </p>
      )}
      {props.writer && (
        <ChangePresses
          change={change}
          dirty={props.dirty}
          onApply={() => dispatch({ type: 'applyRequested', seq: change.seq })}
          onRepreview={() => dispatch({ type: 'repreview' })}
          onCancel={() => dispatch({ type: 'closed' })}
        />
      )}
    </section>
  )
}

// ChangePresses previews a stale or failed change again, applies a previewed
// one, or closes it.
function ChangePresses(props: {
  change: ProviderChange
  dirty: boolean
  onApply: () => void
  onRepreview: () => void
  onCancel: () => void
}) {
  const s = props.change.step
  return (
    <div className="flex flex-wrap gap-2">
      {s.kind === 'stale' || s.kind === 'previewFailed' ? (
        <button
          type="button"
          onClick={props.onRepreview}
          className={pressClass}
        >
          <LuRefreshCw aria-hidden />
          Preview again
        </button>
      ) : (
        <button
          type="button"
          disabled={!canApply(props.change) || props.dirty}
          onClick={props.onApply}
          className={pressClass}
        >
          {s.kind === 'applying' ? 'Saving…' : 'Apply provider'}
        </button>
      )}
      <button
        type="button"
        disabled={s.kind === 'applying'}
        onClick={props.onCancel}
        className={pressClass}
      >
        Cancel
      </button>
    </div>
  )
}

// PreviewFacts states what a previewed change does: the candidate's locked
// plan, what it adds and drops, the settings it does not carry over and
// what the service warns about.
function PreviewFacts({ preview }: { preview: PreviewProviderChangeResponse }) {
  const plan = preview.candidatePlan
  return (
    <>
      {plan && <PlanFacts preview={preview} />}
      <ChangeRows rows={comparisonRows(preview)} />
      <Uncarried preview={preview} />
      {(preview.warnings ?? []).map((w) => (
        <p key={w} className="text-warning">
          {w}
        </p>
      ))}
      <PublishedConfig preview={preview} />
    </>
  )
}

// PlanFacts states the candidate's locked plan and its trust.
function PlanFacts({ preview }: { preview: PreviewProviderChangeResponse }) {
  const plan = preview.candidatePlan ?? {}
  const verified = plan.trustVerified ?? false
  return (
    <>
      <FactList dense>
        <FactRow label="Plan" value={plan.planDigest ?? ''} />
        <FactRow
          label="Packages"
          value={String(plan.packages?.length ?? 0)}
          kind="text"
          sub={sizeText(preview.comparison?.sizeDeltaBytes)}
        />
        {plan.kernelRelease && (
          <FactRow
            label="Kernel"
            value={plan.kernelRelease}
            kind="text"
            sub={kernelModeText(plan.kernelConfigMode)}
          />
        )}
        <FactRow
          label="Signatures"
          value={
            verified
              ? `Verified by ${plan.trustVerifier || 'the sources service'}`
              : 'Not verified'
          }
          kind="text"
          sub={plan.trustKeyFingerprint || undefined}
        />
      </FactList>
      {!(plan.releaseAuthorized ?? false) && (
        <p className="text-foreground-alt">
          A preview: nothing is saved or built until you apply it, and a build
          still needs release approval.
        </p>
      )}
    </>
  )
}

// comparisonRows lists the packages, services and licenses a change adds,
// drops and changes.
function comparisonRows(
  preview: PreviewProviderChangeResponse,
): [string, string[]][] {
  const c = preview.comparison
  if (!c) return []
  const signed = (add?: string[], drop?: string[]) => [
    ...(add ?? []).map((s) => `+${s}`),
    ...(drop ?? []).map((s) => `-${s}`),
  ]
  return [
    ['Adds', (c.addedPackages ?? []).map(pkgText)],
    ['Drops', (c.removedPackages ?? []).map(pkgText)],
    [
      'Changes',
      (c.changedVersions ?? []).map(
        (v) =>
          `${v.name ?? ''} ${v.leftVersion ?? ''} to ${v.rightVersion ?? ''}`,
      ),
    ],
    ['Services', signed(c.addedServices, c.removedServices)],
    ['Licenses', signed(c.addedLicenses, c.removedLicenses)],
  ]
}

// Uncarried lists the settings a change does not carry to the new
// provider, and says the old ones are kept.
function Uncarried({ preview }: { preview: PreviewProviderChangeResponse }) {
  const uncarried = preview.uncarriedSettings ?? []
  const kept = preview.preservedPreviousDraft
  return (
    <>
      {uncarried.length > 0 && (
        <div className="text-warning flex flex-col gap-0.5">
          <p>
            These settings are not carried to{' '}
            {providerLabel(preview.candidateProvider)}:
          </p>
          <ul aria-label="Settings not carried over" className="flex flex-col">
            {uncarried.map((u) => (
              <li key={u.key} className="font-mono break-words">
                {u.key}={u.value}
                {u.reason ? ` (${u.reason})` : ''}
              </li>
            ))}
          </ul>
        </div>
      )}
      {kept && (
        <p className="text-foreground-alt">
          The {providerLabel(kept.selection?.provider)} settings are kept as a
          draft you can restore.
        </p>
      )}
    </>
  )
}

// PublishedConfig shows a prebuilt kernel's published config, or says it
// publishes none.
function PublishedConfig({
  preview,
}: {
  preview: PreviewProviderChangeResponse
}) {
  const plan = preview.candidatePlan
  const published = plan?.publishedKernelConfig ?? []
  if (plan?.kernelConfigMode === KernelConfigMode.PREBUILT_OPAQUE)
    return (
      <p className="text-foreground-alt">
        This kernel publishes no config, so its Linux options cannot be read.
      </p>
    )
  if (published.length === 0) return null
  return (
    <details>
      <summary className="focus-ring text-foreground-alt cursor-pointer">
        Published kernel config ({published.length} options)
      </summary>
      <dl className="flex max-h-48 flex-col overflow-y-auto font-mono">
        {published.map((kv) => (
          <div key={kv.key} className="flex gap-2">
            <dt className="min-w-0 truncate">{kv.key}</dt>
            <dd className="text-foreground-alt">{kv.value}</dd>
          </div>
        ))}
      </dl>
    </details>
  )
}

// ChangeRows lists what a change adds, drops and changes.
function ChangeRows({ rows }: { rows: [string, string[]][] }) {
  const shown = rows.filter(([, names]) => names.length > 0)
  if (shown.length === 0) return null
  return (
    <dl aria-label="Change to the packages" className="flex flex-col gap-0.5">
      {shown.map(([label, names]) => (
        <div key={label} className="flex gap-2">
          <dt className="text-foreground-alt w-16 shrink-0">{label}</dt>
          <dd className="min-w-0 font-mono break-words">{names.join(', ')}</dd>
        </div>
      ))}
    </dl>
  )
}

// chosenPin is the picked version, or the first one listed.
function chosenPin(pins: Listing<PinOption>, pin: string): string {
  const items = pins.state === 'loaded' ? pins.items : []
  return items.some((o) => o.pin === pin) ? pin : (items[0]?.pin ?? '')
}

// selectionText names a slot's provider and suite.
function selectionText(s: ProviderSourceSelection | undefined): string {
  if (!s?.provider) return 'Not chosen'
  const suite = s.suite ? ` ${s.suite}` : ''
  return `${providerLabel(s.provider)}${suite}`
}

// pinText names the pinned snapshot of a slot.
function pinText(s: ProviderSourceSelection | undefined): string | undefined {
  const i = s?.snapshotInput
  if (!i?.objectKey) return undefined
  return `${i.objectKey} at ${(i.pin ?? '').slice(0, 12)}`
}

// kernelModeText says whether a kernel's options are editable.
function kernelModeText(
  mode: KernelConfigMode | undefined,
): string | undefined {
  switch (mode) {
    case KernelConfigMode.SOURCE_KCONFIG:
      return 'Built from source, options editable'
    case KernelConfigMode.PREBUILT_PUBLISHED_CONFIG:
      return 'Prebuilt, published config'
    case KernelConfigMode.PREBUILT_OPAQUE:
      return 'Prebuilt, no published config'
    default:
      return undefined
  }
}

// targetText names the target architecture, C library and boot protocol.
function targetText(v: InspectWorkspaceSourcesResponse): string {
  const parts = [v.targetArch, v.targetAbi, v.bootProtocol].filter(Boolean)
  return parts.length ? parts.join(', ') : 'Not set'
}

// sizeText states a size change in MiB.
function sizeText(delta: bigint | undefined): string | undefined {
  if (!delta) return undefined
  const mib = Number(delta) / (1024 * 1024)
  return `${mib > 0 ? '+' : ''}${mib.toFixed(1)} MiB`
}

// savedText dates a kept draft.
function savedText(unix: bigint | undefined): string {
  if (!unix) return ''
  return `saved ${new Date(Number(unix) * 1000).toISOString().slice(0, 10)}`
}

// pkgText names a package at its version.
function pkgText(p: PackageSummary): string {
  return p.version ? `${p.name ?? ''} ${p.version}` : (p.name ?? '')
}
