import type { ReactNode } from 'react'
import { LuCloud, LuHardDrive, LuRefreshCcw } from 'react-icons/lu'

import { LoadingCard } from '@s4wave/web/ui/loading/LoadingCard.js'
import { ViewerStatus } from '@s4wave/web/object/ViewerStatus.js'
import {
  V86WizardConfig_Source,
  type V86WizardConfig,
} from '@s4wave/sdk/vm/v86-wizard.pb.js'

import type { ExistingVm } from '../vm/v86-creation.js'
import {
  formatV86ImageLabel,
  getV86CatalogErrorCopy,
  type V86ImageEntry,
} from '../vm/v86-images.js'
import type { CdnV86Catalog } from '../vm/useCdnV86Catalog.js'
import { V86ImageRow } from './V86ImageRow.js'
import type { V86ListingsFailure, V86ListingsStatus } from './v86-listings.js'

// V86SourceStepProps describes the images a new VM can boot.
export interface V86SourceStepProps {
  cfg: V86WizardConfig
  // existingDefault is the newest VM in the Space that has an image.
  existingDefault: ExistingVm | undefined
  inSpaceImages: V86ImageEntry[]
  // pending is set while the Space's images and VMs are still loading.
  pending: boolean
  // failures lists each listing that could not be read. pending stays set.
  failures?: V86ListingsFailure[]
  // waiting identifies the listing the loading card says is being read.
  waiting?: V86ListingsStatus['waiting']
  // stopped is set when the complete image list stopped following changes.
  stopped?: V86ListingsFailure | null
  // catalog is the published images, followed since the wizard opened.
  catalog: CdnV86Catalog
  onSelectInSpace: (imageKey: string) => void
  onSelectCatalog: (objectKey: string) => void
}

// waitingViews is the loading card for each listing still being read.
const waitingViews = {
  images: {
    state: 'active',
    title: 'Looking for VM images in this Space',
  },
  vms: {
    state: 'active',
    title: 'Looking for VMs in this Space',
  },
} as const

/**
 * V86SourceStep is the first wizard step: choose the image the VM boots,
 * from this Space or from the published catalog, in one list. The images in
 * the Space come first, since a new VM most often joins the ones it has.
 */
export function V86SourceStep({
  cfg,
  existingDefault,
  inSpaceImages,
  pending,
  failures = [],
  waiting = null,
  stopped = null,
  catalog,
  onSelectInSpace,
  onSelectCatalog,
}: V86SourceStepProps) {
  const fromCatalog = cfg.source === V86WizardConfig_Source.LINK_FROM_CDN
  const hasSpaceRows = !!existingDefault?.imageKey || inSpaceImages.length !== 0
  const showSpace =
    hasSpaceRows || failures.length !== 0 || !!stopped || !!waiting

  return (
    <div className="flex flex-col gap-4">
      {showSpace && (
        <ImageGroup title="In this Space">
          <SpaceRows
            cfg={cfg}
            existingDefault={existingDefault}
            inSpaceImages={inSpaceImages}
            failures={failures}
            waiting={waiting}
            stopped={stopped}
            onSelectInSpace={onSelectInSpace}
          />
        </ImageGroup>
      )}
      <ImageGroup title={pending || hasSpaceRows ? 'Catalog' : undefined}>
        <CatalogRows
          catalog={catalog}
          selectedKey={fromCatalog ? (cfg.cdnSourceObjectKey ?? '') : ''}
          onSelect={onSelectCatalog}
        />
      </ImageGroup>
    </div>
  )
}

/** ImageGroup is a labeled list of image rows. */
function ImageGroup({
  title,
  children,
}: {
  title?: string
  children: ReactNode
}) {
  return (
    <section className="flex flex-col gap-2">
      {title && (
        <h3 className="text-foreground-alt text-xs font-medium select-none">
          {title}
        </h3>
      )}
      {children}
    </section>
  )
}

// SpaceRows lists the images in this Space, the image of its newest VM
// first, under the state of each listing that has not finished.
function SpaceRows({
  cfg,
  existingDefault,
  inSpaceImages,
  failures,
  waiting,
  stopped,
  onSelectInSpace,
}: Pick<
  V86SourceStepProps,
  'cfg' | 'existingDefault' | 'inSpaceImages' | 'onSelectInSpace'
> &
  Required<Pick<V86SourceStepProps, 'failures' | 'waiting' | 'stopped'>>) {
  // Split the newest VM's image from the rest so it leads the list.
  const fromSpace = cfg.source === V86WizardConfig_Source.EXISTING_IN_SPACE
  const inheritKey = existingDefault?.imageKey ?? ''
  const inheritImage = inSpaceImages.find((e) => e.objectKey === inheritKey)
  const otherImages = inSpaceImages.filter((e) => e.objectKey !== inheritKey)
  return (
    <>
      {failures.map((failure) => (
        <LoadingCard
          key={failure.title}
          view={{
            state: 'error',
            title: failure.title,
            error: failure.message,
            onRetry: failure.retry,
          }}
        />
      ))}
      {stopped && (
        <ViewerStatus
          state="failed"
          message={`${stopped.title}: ${stopped.message}`}
          retry={stopped.retry}
        />
      )}
      {waiting && <LoadingCard view={waitingViews[waiting]} />}
      {existingDefault && inheritKey && (
        <V86ImageRow
          icon={<LuRefreshCcw />}
          title={`Same image as ${existingDefault.name}`}
          detail={inheritImage ? formatV86ImageLabel(inheritImage.image) : ''}
          selected={fromSpace && cfg.imageObjectKey === inheritKey}
          onSelect={() => onSelectInSpace(inheritKey)}
        />
      )}
      {otherImages.map((entry) => (
        <V86ImageRow
          key={entry.objectKey}
          icon={<LuHardDrive />}
          title={formatV86ImageLabel(entry.image)}
          detail={entry.image.distro ?? ''}
          selected={fromSpace && cfg.imageObjectKey === entry.objectKey}
          onSelect={() => onSelectInSpace(entry.objectKey)}
        />
      ))}
    </>
  )
}

// CatalogRows lists the published images in each state of the catalog:
// placeholder rows while the first listing loads, the failure with Retry,
// an empty note, or one row per image.
function CatalogRows({
  catalog,
  selectedKey,
  onSelect,
}: {
  catalog: CdnV86Catalog
  selectedKey: string
  onSelect: (objectKey: string) => void
}) {
  switch (catalog.status) {
    case 'loading':
      return (
        <div role="status" aria-label="Loading published images">
          <div className="bg-foreground/5 h-12 animate-pulse rounded-md" />
        </div>
      )
    case 'failed': {
      const copy = getV86CatalogErrorCopy(catalog.error)
      return (
        <LoadingCard
          view={{
            state: 'error',
            title: copy.title,
            detail: copy.detail,
            onRetry: copy.unpublished ? undefined : catalog.retry,
          }}
        />
      )
    }
    case 'ready':
      if (catalog.entries.length === 0) {
        return (
          <p className="text-foreground-alt text-xs">
            No images are published yet.
          </p>
        )
      }
      return catalog.entries.map((entry) => (
        <V86ImageRow
          key={entry.objectKey}
          icon={<LuCloud />}
          title={formatV86ImageLabel(entry.image)}
          detail={describeEntry(entry)}
          selected={entry.objectKey === selectedKey}
          onSelect={() => onSelect(entry.objectKey)}
        />
      ))
  }
}

// describeEntry summarizes a catalog image's distribution and tags.
function describeEntry(entry: V86ImageEntry): string {
  if (entry.metadataError) return 'Image details are unavailable.'
  return [entry.image.distro, entry.image.tags?.join(', ')]
    .filter(Boolean)
    .join(' · ')
}
