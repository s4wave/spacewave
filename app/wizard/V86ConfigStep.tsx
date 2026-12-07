import { LuCloud, LuHardDrive } from 'react-icons/lu'

import { Button } from '@s4wave/web/ui/button.js'
import { SegmentedControl } from '@s4wave/web/ui/SegmentedControl.js'
import type { V86Image } from '@s4wave/sdk/vm/v86.pb.js'
import {
  V86WizardConfig_Source,
  type V86WizardConfig,
} from '@s4wave/sdk/vm/v86-wizard.pb.js'

import type { ExistingVm } from '../vm/v86-creation.js'
import { formatV86ImageLabel, type V86ImageEntry } from '../vm/v86-images.js'
import { DEFAULT_V86_MEMORY_MB } from '../vm/v86-wizard-config.js'
import { WizardNameField } from './WizardNameField.js'

// memoryOptions lists the memory sizes a new VM can choose.
const memoryOptions = [64, 128, 256, 512, 1024].map((mb) => ({
  value: mb,
  label: mb < 1024 ? `${mb} MB` : `${mb / 1024} GB`,
}))

// memoryNote says what the chosen memory means for the VM. The VM allocates
// all of its memory on this device when it starts.
function memoryNote(memoryMb: number): string {
  if (memoryMb === DEFAULT_V86_MEMORY_MB) return 'Recommended for most images.'
  if (memoryMb < DEFAULT_V86_MEMORY_MB) {
    return 'Most Linux images need 256 MB to boot.'
  }
  return 'The VM holds this much of this device’s memory while it runs.'
}

// V86ConfigStepProps describes the VM being configured.
export interface V86ConfigStepProps {
  cfg: V86WizardConfig
  name: string
  onNameChange: (name: string) => void
  memoryMb: number
  onMemoryChange: (memoryMb: number) => void
  inSpaceImages: V86ImageEntry[]
  // cdnImage is the chosen catalog image once it has loaded.
  cdnImage: V86Image | undefined
  existingDefault: ExistingVm | undefined
  // onChangeImage returns to the image step.
  onChangeImage: () => void
}

/**
 * V86ConfigStep is the second wizard step: the VM's name, the image it
 * boots with a way back to change it, and its memory.
 */
export function V86ConfigStep({
  cfg,
  name,
  onNameChange,
  memoryMb,
  onMemoryChange,
  inSpaceImages,
  cdnImage,
  existingDefault,
  onChangeImage,
}: V86ConfigStepProps) {
  const fromCatalog = cfg.source === V86WizardConfig_Source.LINK_FROM_CDN
  const ImageIcon = fromCatalog ? LuCloud : LuHardDrive

  return (
    <>
      <WizardNameField
        label="VM name"
        value={name}
        onChange={onNameChange}
        placeholder="debian-lab"
      />
      <section className="flex flex-col gap-2">
        <h3 className="text-foreground text-xs font-medium select-none">
          Image
        </h3>
        <div className="border-foreground/8 flex min-h-12 items-center gap-3 rounded-md border px-3 py-2">
          <ImageIcon
            aria-hidden
            className="text-foreground-alt size-4 shrink-0"
          />
          <span className="text-foreground min-w-0 flex-1 truncate text-sm">
            {describeImage(cfg, inSpaceImages, cdnImage, existingDefault)}
          </span>
          <Button variant="ghost" size="sm" onClick={onChangeImage}>
            Change image
          </Button>
        </div>
      </section>
      <section className="flex flex-col gap-2">
        <h3 className="text-foreground text-xs font-medium select-none">
          Memory
        </h3>
        <SegmentedControl
          label="Memory"
          options={memoryOptions}
          value={memoryMb}
          onChange={onMemoryChange}
        />
        <p className="text-foreground-alt text-xs" aria-live="polite">
          {memoryNote(memoryMb)}
        </p>
      </section>
    </>
  )
}

// describeImage identifies the image the config boots.
function describeImage(
  cfg: V86WizardConfig,
  inSpaceImages: V86ImageEntry[],
  cdnImage: V86Image | undefined,
  existingDefault: ExistingVm | undefined,
): string {
  // A catalog image is named once its metadata has loaded.
  if (cfg.source === V86WizardConfig_Source.LINK_FROM_CDN) {
    return cdnImage ? formatV86ImageLabel(cdnImage) : 'Loading the image…'
  }
  const entry = inSpaceImages.find((e) => e.objectKey === cfg.imageObjectKey)
  if (entry) return formatV86ImageLabel(entry.image)
  if (existingDefault && existingDefault.imageKey === cfg.imageObjectKey) {
    return `Same image as ${existingDefault.name}`
  }
  return cfg.imageObjectKey || 'Not selected'
}
