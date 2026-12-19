import { useState } from 'react'
import { LuCircleAlert, LuFolderInput, LuRefreshCw } from 'react-icons/lu'

import { SystemSourceMode } from '@go/github.com/s4wave/spacewave/os/workspace/workspace.pb.js'

import type { Listing, PinOption, SourceOption } from './project-sources.js'
import { fieldClass, pressClass } from './setup-styles.js'
import { formatSourceRef, type SourceProblem } from './source-ref.js'

/** ProjectRequest is the import a person asked for. */
export interface ProjectRequest {
  mode: SystemSourceMode
  // sourceRoot is "<key>@<pin>" for the chosen Space object and version.
  sourceRoot: string
  skiffWorkspaceName: string
  // name names a new OS Config; empty keeps the imported one.
  name: string
}

/** ProjectImportProps picks a project's source and imports it. */
export interface ProjectImportProps {
  // fresh is true for an OS Config with no source yet.
  fresh: boolean
  writer: boolean
  sources: Listing<SourceOption>
  // source is the chosen Space object; onSource chooses another, so the
  // owner can read its versions.
  source?: SourceOption
  onSource: (source: SourceOption | undefined) => void
  pins: Listing<PinOption>
  importing: boolean
  problem?: SourceProblem
  onImport: (req: ProjectRequest) => void
  onCancel?: () => void
}

const kindLabel: Record<SourceOption['kind'], string> = {
  repo: 'Git repository',
  worktree: 'Git worktree',
  unixfs: 'Folder',
}

/**
 * ProjectImport starts or changes an OS Config's project: SkiffOS layers or
 * a standalone Buildroot tree, read from a Git repository, worktree or folder
 * in this Space at one fixed version. The Worker reads that version and
 * never changes it. A person who cannot edit the Space sees why instead.
 */
export function ProjectImport(p: ProjectImportProps) {
  const [mode, setMode] = useState(SystemSourceMode.SKIFFOS)
  const [pin, setPin] = useState('')
  const [skiffWorkspace, setSkiffWorkspace] = useState('default')
  const [name, setName] = useState('')

  if (!p.writer) return <NoSourceNotice />

  const pins = p.pins.state === 'loaded' ? p.pins.items : []
  const chosenPin = pins.some((o) => o.pin === pin) ? pin : (pins[0]?.pin ?? '')
  const standalone = mode === SystemSourceMode.STANDALONE_BUILDROOT

  // submit asks for the chosen source at the chosen version.
  function submit() {
    if (!p.source || !chosenPin) return
    p.onImport({
      mode,
      sourceRoot: formatSourceRef(p.source.key, chosenPin),
      skiffWorkspaceName: standalone ? '' : skiffWorkspace.trim(),
      name: name.trim(),
    })
  }

  return (
    <form
      aria-label="Project source"
      className="flex max-w-xl flex-col gap-4 text-xs"
      onSubmit={(e) => {
        e.preventDefault()
        submit()
      }}
    >
      <div className="flex flex-col gap-1">
        <h2 className="text-sm font-medium">
          {p.fresh ? 'Start an OS Config' : 'Change the project source'}
        </h2>
        <p className="text-foreground-alt">
          Choose the SkiffOS or Buildroot tree this OS Config builds from. The
          Worker reads it from this Space at the version you pick and never
          changes it.
        </p>
      </div>
      <ModeField standalone={standalone} onMode={setMode} />
      <SourceField
        sources={p.sources}
        source={p.source}
        onSource={(s) => {
          setPin('')
          p.onSource(s)
        }}
      />
      {p.source && (
        <PinField pins={p.pins} value={chosenPin} onChange={setPin} />
      )}
      {!standalone && (
        <TextField
          label="SkiffOS workspace"
          value={skiffWorkspace}
          onChange={setSkiffWorkspace}
          placeholder="default"
        />
      )}
      {p.fresh && (
        <TextField
          label="Name"
          ariaLabel="OS Config name"
          value={name}
          onChange={setName}
          placeholder="Garage Pi"
        />
      )}
      {p.problem && (
        <ImportProblem problem={p.problem} standalone={standalone} />
      )}
      <div className="flex gap-2">
        <button
          type="submit"
          disabled={!p.source || !chosenPin || p.importing}
          className={`${pressClass} bg-foreground/5`}
        >
          <LuFolderInput aria-hidden />
          {p.importing ? 'Importing…' : 'Import'}
        </button>
        {p.onCancel && (
          <button type="button" onClick={p.onCancel} className={pressClass}>
            Cancel
          </button>
        )}
      </div>
    </form>
  )
}

// NoSourceNotice tells a reader why an OS Config shows no project.
function NoSourceNotice() {
  return (
    <section
      aria-label="Project source"
      className="flex flex-col gap-2 text-xs"
    >
      <h2 className="text-sm font-medium">No project source</h2>
      <p className="text-foreground-alt">
        This OS Config has no project source yet. Someone who can edit this
        Space can import one.
      </p>
    </section>
  )
}

// ModeField picks SkiffOS layers or a standalone Buildroot tree.
function ModeField(props: {
  standalone: boolean
  onMode: (mode: SystemSourceMode) => void
}) {
  const choices = [
    {
      mode: SystemSourceMode.SKIFFOS,
      label: 'SkiffOS layers over Buildroot',
      on: !props.standalone,
    },
    {
      mode: SystemSourceMode.STANDALONE_BUILDROOT,
      label: 'Standalone Buildroot',
      on: props.standalone,
    },
  ]
  return (
    <fieldset className="flex flex-col gap-1">
      <legend className="text-foreground-alt mb-1">Project type</legend>
      {choices.map((c) => (
        <label
          key={c.mode}
          className="min-h-viewer-row flex items-center gap-2"
        >
          <input
            type="radio"
            name="project-type"
            className="focus-ring"
            checked={c.on}
            onChange={() => props.onMode(c.mode)}
          />
          <span>{c.label}</span>
        </label>
      ))}
    </fieldset>
  )
}

// TextField is one labeled text input of the import form.
function TextField(props: {
  label: string
  ariaLabel?: string
  value: string
  onChange: (value: string) => void
  placeholder: string
}) {
  return (
    <label className="flex flex-col gap-1">
      <span className="text-foreground-alt">{props.label}</span>
      <input
        type="text"
        aria-label={props.ariaLabel ?? props.label}
        value={props.value}
        onChange={(e) => props.onChange(e.target.value)}
        placeholder={props.placeholder}
        className={fieldClass}
      />
    </label>
  )
}

// ImportProblem states why the last import failed. The Worker reads only
// SkiffOS projects so far, so a standalone import names that limit.
function ImportProblem(props: { problem: SourceProblem; standalone: boolean }) {
  return (
    <p role="alert" className="text-destructive flex gap-2">
      <LuCircleAlert aria-hidden className="mt-0.5 size-3.5 shrink-0" />
      <span>
        {props.standalone && props.problem.kind === 'notSkiffOS'
          ? 'The Worker cannot import a standalone Buildroot project yet. Choose SkiffOS layers to import this source.'
          : props.problem.text}
      </span>
    </p>
  )
}

/**
 * SourceField picks one Space object a pinned input is read from. label
 * names the input; empty says what to add when the Space has none.
 */
export function SourceField(props: {
  sources: Listing<SourceOption>
  source?: SourceOption
  onSource: (s: SourceOption | undefined) => void
  label?: string
  empty?: string
}) {
  const label = props.label ?? 'Source'
  const s = props.sources
  if (s.state === 'loading')
    return (
      <p role="status" className="text-foreground-alt">
        Reading this Space's sources…
      </p>
    )
  if (s.state === 'failed')
    return (
      <p role="alert" className="text-destructive flex items-center gap-2">
        <span>Could not read this Space's sources: {s.message}</span>
        {s.retry && (
          <button type="button" onClick={s.retry} className={pressClass}>
            <LuRefreshCw aria-hidden />
            Try again
          </button>
        )}
      </p>
    )
  if (s.items.length === 0)
    return (
      <p className="text-foreground-alt">
        {props.empty ??
          'This Space has no Git repository, worktree or folder to import. Add the SkiffOS or Buildroot tree to this Space, then choose it here.'}
      </p>
    )
  return (
    <label className="flex flex-col gap-1">
      <span className="text-foreground-alt">{label}</span>
      <select
        aria-label={label}
        value={props.source?.key ?? ''}
        onChange={(e) =>
          props.onSource(s.items.find((o) => o.key === e.target.value))
        }
        className={fieldClass}
      >
        <option value="">Choose a source</option>
        {s.items.map((o) => (
          <option key={o.key} value={o.key}>
            {o.key} ({kindLabel[o.kind]})
          </option>
        ))}
      </select>
    </label>
  )
}

/** PinField picks one immutable version of the chosen source. */
export function PinField(props: {
  pins: Listing<PinOption>
  value: string
  onChange: (pin: string) => void
  label?: string
}) {
  const label = props.label ?? 'Version'
  const s = props.pins
  if (s.state === 'loading')
    return (
      <p role="status" className="text-foreground-alt">
        Reading versions…
      </p>
    )
  if (s.state === 'failed')
    return (
      <p role="alert" className="text-destructive">
        Could not read this source's versions: {s.message}
      </p>
    )
  if (s.items.length === 0)
    return (
      <p className="text-foreground-alt">
        This source has no version to pin yet. Commit to it, or choose another.
      </p>
    )
  return (
    <label className="flex flex-col gap-1">
      <span className="text-foreground-alt">{label}</span>
      <select
        aria-label={label}
        value={props.value}
        onChange={(e) => props.onChange(e.target.value)}
        className={fieldClass}
      >
        {s.items.map((o) => (
          <option key={o.pin} value={o.pin}>
            {o.label}
          </option>
        ))}
      </select>
    </label>
  )
}
