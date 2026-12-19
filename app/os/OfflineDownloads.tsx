import {
  LuCircleAlert,
  LuFolderInput,
  LuPin,
  LuRefreshCw,
  LuX,
} from 'react-icons/lu'

import type { SkiffOSWorkspace } from '@go/github.com/s4wave/spacewave/os/workspace/workspace.pb.js'
import { FactList, FactRow } from '@s4wave/web/ui/FactList.js'

import {
  clearDownloads,
  downloadsPin,
  downloadsText,
  setDownloads,
  type DownloadsCheck,
} from './downloads-pin.js'
import type { Listing, PinOption, SourceOption } from './project-sources.js'
import { PinField, SourceField } from './ProjectImport.js'
import { pressClass } from './setup-styles.js'

/**
 * DownloadsPicker is what the owner of the Space reads supplies: the check
 * of the saved pin, and while choosing, the Space's folders, the chosen
 * one and its versions.
 */
export interface DownloadsPicker {
  check: DownloadsCheck
  choosing: boolean
  onChoosing: (choosing: boolean) => void
  folders: Listing<SourceOption>
  folder?: SourceOption
  onFolder: (folder: SourceOption | undefined) => void
  versions: Listing<PinOption>
}

/** OfflineDownloadsProps shows and edits an OS Config's downloads pin. */
export interface OfflineDownloadsProps {
  workspace: SkiffOSWorkspace
  editable: boolean
  onChange: (next: SkiffOSWorkspace) => void
  picker: DownloadsPicker
}

/**
 * OfflineDownloads shows the folder of Buildroot download archives an OS
 * Config pins and whether the Worker would accept it, and lets an editor
 * choose, re-pin or clear it. Each change is one draft edit of the two
 * fields; Save writes it with the rest of the draft.
 */
export function OfflineDownloads(p: OfflineDownloadsProps) {
  const pin = downloadsPin(p.workspace)
  const check = p.picker.check
  const set = !!(pin.key || pin.revision)

  return (
    <section aria-label="Offline downloads" className="flex flex-col gap-1">
      <h3 className="text-foreground-alt font-medium">Offline downloads</h3>
      {set && (
        <FactList dense>
          <FactRow label="Folder" value={pin.key} />
          <FactRow label="Version" value={pin.revision} />
        </FactList>
      )}
      <CheckLine check={check} />
      {p.editable &&
        (p.picker.choosing ? (
          <ChooseFolder
            picker={p.picker}
            onPick={(next) => {
              p.onChange(setDownloads(p.workspace, next))
              p.picker.onChoosing(false)
            }}
          />
        ) : (
          <div className="flex flex-wrap gap-2">
            {check.kind === 'problem' && check.current && (
              <button
                type="button"
                className={pressClass}
                onClick={() =>
                  p.onChange(
                    setDownloads(p.workspace, {
                      key: pin.key.trim(),
                      revision: check.current ?? '',
                    }),
                  )
                }
              >
                <LuPin aria-hidden />
                Pin current contents
              </button>
            )}
            <button
              type="button"
              className={pressClass}
              onClick={() => p.picker.onChoosing(true)}
            >
              <LuFolderInput aria-hidden />
              {set ? 'Change folder' : 'Choose folder'}
            </button>
            {set && (
              <button
                type="button"
                className={pressClass}
                onClick={() => p.onChange(clearDownloads(p.workspace))}
              >
                <LuX aria-hidden />
                Clear
              </button>
            )}
          </div>
        ))}
    </section>
  )
}

// CheckLine says whether the Worker would accept the saved pin, and why not.
function CheckLine(props: { check: DownloadsCheck }) {
  const c = props.check
  const text = downloadsText(c)
  if (c.kind === 'problem' || c.kind === 'unreadable')
    return (
      <p role="alert" className="text-destructive flex items-start gap-2">
        <LuCircleAlert aria-hidden className="mt-0.5 size-3.5 shrink-0" />
        <span className="max-w-prose min-w-0">{text}</span>
        {c.kind === 'unreadable' && c.retry && (
          <button type="button" onClick={c.retry} className={pressClass}>
            <LuRefreshCw aria-hidden />
            Try again
          </button>
        )}
      </p>
    )
  return (
    <p
      role={c.kind === 'checking' ? 'status' : undefined}
      className="text-foreground-alt max-w-prose"
    >
      {text}
    </p>
  )
}

// ChooseFolder picks a UnixFS folder in this Space and one of its versions.
function ChooseFolder(props: {
  picker: DownloadsPicker
  onPick: (pin: { key: string; revision: string }) => void
}) {
  const { folders, folder, onFolder, versions, onChoosing } = props.picker
  const version = versions.state === 'loaded' ? versions.items[0]?.pin : ''
  return (
    <form
      aria-label="Choose offline downloads"
      className="flex max-w-xl flex-col gap-3"
      onSubmit={(e) => {
        e.preventDefault()
        if (folder && version)
          props.onPick({ key: folder.key, revision: version })
      }}
    >
      <SourceField
        sources={folders}
        source={folder}
        onSource={onFolder}
        label="Downloads folder"
        empty="This Space has no folder. Add a folder holding Buildroot download archives to this Space, then choose it here."
      />
      {folder && (
        <PinField
          pins={versions}
          value={version ?? ''}
          // A folder has one version, its current contents.
          onChange={() => undefined}
          label="Downloads version"
        />
      )}
      <div className="flex gap-2">
        <button
          type="submit"
          disabled={!folder || !version}
          className={pressClass}
        >
          <LuPin aria-hidden />
          Pin this folder
        </button>
        <button
          type="button"
          className={pressClass}
          onClick={() => {
            onFolder(undefined)
            onChoosing(false)
          }}
        >
          Cancel
        </button>
      </div>
    </form>
  )
}
