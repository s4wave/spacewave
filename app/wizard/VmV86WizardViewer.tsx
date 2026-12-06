import {
  useCallback,
  useEffect,
  useMemo,
  useReducer,
  useRef,
  useState,
} from 'react'
import { LuMonitor } from 'react-icons/lu'

import { resourceContent } from '@aptre/bldr-sdk/hooks/index.js'
import {
  useResource,
  useResourceValue,
} from '@aptre/bldr-sdk/hooks/useResource.js'
import type { Root } from '@s4wave/sdk/root/root.js'
import type { V86Image } from '@s4wave/sdk/vm/v86.pb.js'
import { V86ImageTypeID } from '@s4wave/sdk/vm/v86_typeid.pb.js'
import {
  V86WizardConfig,
  V86WizardConfig_Source,
} from '@s4wave/sdk/vm/v86-wizard.pb.js'
import type { EngineWorldState } from '@s4wave/sdk/world/engine-state.js'
import { SpaceContainerContext } from '@s4wave/web/contexts/SpaceContainerContext.js'
import { useEntitySet } from '@s4wave/web/hooks/useEntitySet.js'
import { useRootResource } from '@s4wave/web/hooks/useRootResource.js'
import type { ObjectViewerComponentProps } from '@s4wave/web/object/object.js'
import { toast } from '@s4wave/web/ui/toaster.js'

import { markQuickstartStartupBoundary } from '../quickstart/startup-boundary.js'
import {
  buildVmCreationRequest,
  createVm,
  finalizeBlocker,
  listExistingVms,
  vmCreationReducer,
  type ExistingVm,
  type VmCreationRequest,
  type VmCreationStage,
  type VmCreationState,
} from '../vm/v86-creation.js'
import {
  loadCdnV86Image,
  v86ImageDecoder,
  v86ImageEntries,
  type V86ImageEntry,
} from '../vm/v86-images.js'
import {
  DEFAULT_V86_MEMORY_MB,
  seedV86WizardConfig,
  V86_USER_IMAGE_OBJECT_KEY,
} from '../vm/v86-wizard-config.js'
import { V86CatalogDialog } from './V86CatalogDialog.js'
import { V86ConfigStep } from './V86ConfigStep.js'
import { V86SourceStep } from './V86SourceStep.js'
import { v86ListingsStatus } from './v86-listings.js'
import { VmCreationProgressScreen } from './VmCreationProgressScreen.js'
import { WizardShell } from './WizardShell.js'
import { useWizardState } from './useWizardState.js'
import { wizardFinishView } from './wizard-finish.js'
import { WizardGone } from './WizardGone.js'
import { WizardLoading } from './WizardLoading.js'

// decodeConfig reads the wizard config, or an empty config when the data is
// missing or does not decode.
function decodeConfig(configData: Uint8Array | undefined): V86WizardConfig {
  if (!configData?.length) return V86WizardConfig.create({})
  try {
    return V86WizardConfig.fromBinary(configData)
  } catch {
    return V86WizardConfig.create({})
  }
}

type WizardState = ReturnType<typeof useWizardState>
type WizardResource = WizardState['wizardResource']
type SpaceWorldResource = ReturnType<
  typeof SpaceContainerContext.useContext
>['spaceWorldResource']

/**
 * useV86WizardStartupMarks records the quickstart startup boundaries the
 * wizard reaches: the wizard resource acquired and the name step rendered.
 */
function useV86WizardStartupMarks(
  objectKey: string,
  wizardAcquired: boolean,
  step: number | undefined,
) {
  const acquiredMarkedRef = useRef(false)
  useEffect(() => {
    if (acquiredMarkedRef.current || !wizardAcquired) return
    acquiredMarkedRef.current = true
    markQuickstartStartupBoundary('v86.wizard.resource-acquired', {
      objectKey,
    })
  }, [objectKey, wizardAcquired])

  const nameMarkedRef = useRef(false)
  useEffect(() => {
    if (nameMarkedRef.current || step !== 1) return
    nameMarkedRef.current = true
    markQuickstartStartupBoundary('v86.wizard.name-rendered', {
      objectKey,
    })
  }, [objectKey, step])
}

/**
 * useV86WorldListings loads the VM images and VMs already in the Space and
 * resolves the newest VM that has an image, which new VMs inherit from, with
 * the step's pending state and failures from v86ListingsStatus.
 */
function useV86WorldListings(spaceWorldResource: SpaceWorldResource) {
  const inSpaceImagesResource = useEntitySet(
    spaceWorldResource,
    { case: 'type', typeId: V86ImageTypeID },
    v86ImageDecoder,
  )
  const inSpaceImageSet = resourceContent(inSpaceImagesResource)
  const inSpaceImages = useMemo(
    () => v86ImageEntries(inSpaceImageSet),
    [inSpaceImageSet],
  )

  const existingVmsResource = useResource(
    spaceWorldResource,
    (world: EngineWorldState, signal: AbortSignal) =>
      listExistingVms(world, signal),
    [],
  )
  const existingDefault = useMemo(
    () => existingVmsResource.value?.find((vm) => vm.imageKey),
    [existingVmsResource.value],
  )

  return {
    inSpaceImages,
    existingDefault,
    ...v86ListingsStatus(inSpaceImagesResource, existingVmsResource),
  }
}

/**
 * useVmCreation holds the VM creation the wizard started. Each press runs
 * the creation once on the Space World. Nothing reruns the creation on its
 * own, and once the commit lands the state is done for good, so the VM opens.
 */
function useVmCreation() {
  const { spaceWorld, navigateToObjects } = SpaceContainerContext.useContext()
  const [creation, dispatch] = useReducer(vmCreationReducer, {
    status: 'idle',
  })

  // A running creation stops when the view unmounts.
  const abortRef = useRef<AbortController | null>(null)
  useEffect(() => () => abortRef.current?.abort(), [])

  // start runs one creation of request, from idle or after a failure.
  const runningRef = useRef(false)
  const start = useCallback(
    (request: VmCreationRequest) => {
      if (runningRef.current) return
      runningRef.current = true
      const ctrl = new AbortController()
      abortRef.current = ctrl
      dispatch({ type: 'start', request })
      void createVm(spaceWorld, request, dispatch, ctrl.signal).finally(() => {
        runningRef.current = false
      })
    },
    [spaceWorld],
  )

  // Open the VM once the creation is done, once per creation.
  const openedRef = useRef<VmCreationRequest | null>(null)
  useEffect(() => {
    if (creation.status !== 'done') return
    if (openedRef.current === creation.request) return
    openedRef.current = creation.request
    toast.success(`Created ${creation.request.vmName}`)
    navigateToObjects([creation.request.vmKey])
  }, [creation, navigateToObjects])

  return { creation, startCreation: start }
}

/**
 * useV86ConfigWriter returns the writers for the wizard config: a draft
 * update and a persisted update through the wizard resource.
 */
function useV86ConfigWriter(
  wizardResource: WizardResource,
  handleConfigDataChange: WizardState['handleConfigDataChange'],
) {
  const updateConfigDraft = useCallback(
    (next: V86WizardConfig) => {
      handleConfigDataChange(V86WizardConfig.toBinary(next))
    },
    [handleConfigDataChange],
  )

  const persistConfig = useCallback(
    async (next: V86WizardConfig) => {
      const handle = wizardResource.value
      if (!handle) return
      const data = V86WizardConfig.toBinary(next)
      handleConfigDataChange(data)
      await handle.updateState({ configData: data })
    },
    [handleConfigDataChange, wizardResource],
  )

  return { updateConfigDraft, persistConfig }
}

interface UseV86SeedArgs {
  ready: boolean
  cfg: V86WizardConfig
  existingDefault: ExistingVm | undefined
  inSpaceImages: V86ImageEntry[]
  listingsPending: boolean
  persistConfig: (next: V86WizardConfig) => Promise<void>
}

/**
 * useV86Seed computes an intelligent default once the world listings are
 * loaded and the wizard has no source yet. Prefers inheriting from the newest
 * existing VM, falls back to the newest image in the Space, falls back to
 * LINK_FROM_CDN (the quickstart pre-seed also sets LINK_FROM_CDN explicitly).
 */
function useV86Seed({
  ready,
  cfg,
  existingDefault,
  inSpaceImages,
  listingsPending,
  persistConfig,
}: UseV86SeedArgs) {
  const seededRef = useRef(false)
  useEffect(() => {
    if (seededRef.current || !ready || listingsPending) return
    seededRef.current = true
    if (cfg.source !== V86WizardConfig_Source.SOURCE_UNSPECIFIED) return
    void persistConfig(seedV86WizardConfig(cfg, existingDefault, inSpaceImages))
  }, [
    ready,
    cfg,
    existingDefault,
    inSpaceImages,
    listingsPending,
    persistConfig,
  ])
}

/**
 * useDefaultCdnImage resolves the CDN image for a LINK_FROM_CDN config: the
 * chosen catalog entry, or the discovered default entry, which is then written
 * back to the config. It records the catalog startup boundary once.
 */
function useDefaultCdnImage(
  rootResource: ReturnType<typeof useRootResource>,
  cfg: V86WizardConfig,
  persistConfig: (next: V86WizardConfig) => Promise<void>,
) {
  const defaultCdnImageResource = useResource(
    rootResource,
    (root: Root, signal: AbortSignal) => {
      if (cfg.source !== V86WizardConfig_Source.LINK_FROM_CDN) {
        return Promise.resolve(undefined)
      }
      return loadCdnV86Image(
        root,
        cfg.cdnId ?? '',
        cfg.cdnSourceObjectKey ?? '',
        signal,
      )
    },
    [cfg.source, cfg.cdnId, cfg.cdnSourceObjectKey],
  )

  const catalogMarkedRef = useRef(false)
  useEffect(() => {
    if (
      catalogMarkedRef.current ||
      cfg.source !== V86WizardConfig_Source.LINK_FROM_CDN
    ) {
      return
    }
    if (defaultCdnImageResource.error) {
      catalogMarkedRef.current = true
      markQuickstartStartupBoundary('v86.wizard.catalog-error', {
        error: defaultCdnImageResource.error.message,
      })
      return
    }
    if (!defaultCdnImageResource.loading && defaultCdnImageResource.value) {
      catalogMarkedRef.current = true
      markQuickstartStartupBoundary('v86.wizard.catalog-loaded', {
        objectKey: defaultCdnImageResource.value.objectKey,
      })
    }
  }, [
    cfg.source,
    defaultCdnImageResource.error,
    defaultCdnImageResource.loading,
    defaultCdnImageResource.value,
  ])

  useEffect(() => {
    if (cfg.source !== V86WizardConfig_Source.LINK_FROM_CDN) return
    if (cfg.cdnSourceObjectKey) return
    const entry = defaultCdnImageResource.value
    if (!entry) return
    void persistConfig({
      ...cfg,
      imageObjectKey: cfg.imageObjectKey || V86_USER_IMAGE_OBJECT_KEY,
      cdnSourceObjectKey: entry.objectKey,
      cdnId: cfg.cdnId ?? '',
    })
  }, [cfg, defaultCdnImageResource.value, persistConfig])

  return defaultCdnImageResource.value
}

/** selectedCdnImage returns the resolved CDN image when it is the chosen one. */
function selectedCdnImage(
  cfg: V86WizardConfig,
  entry: V86ImageEntry | null | undefined,
): V86Image | undefined {
  if (cfg.source !== V86WizardConfig_Source.LINK_FROM_CDN) return undefined
  if (!entry) return undefined
  if (cfg.cdnSourceObjectKey && entry.objectKey !== cfg.cdnSourceObjectKey) {
    return undefined
  }
  return entry.image
}

interface UseV86SourceSelectionArgs {
  cfg: V86WizardConfig
  wizardResource: WizardResource
  persistConfig: (next: V86WizardConfig) => Promise<void>
  setOperationError: (message: string) => void
}

/**
 * useV86SourceSelection handles the image source step: picking an in-space
 * image or a CDN catalog entry persists the config and advances to step 1.
 */
function useV86SourceSelection({
  cfg,
  wizardResource,
  persistConfig,
  setOperationError,
}: UseV86SourceSelectionArgs) {
  const [catalogOpen, setCatalogOpen] = useState(false)

  const persistAndAdvance = useCallback(
    (next: V86WizardConfig) => {
      void (async () => {
        await persistConfig(next)
        const handle = wizardResource.value
        if (handle) await handle.updateState({ step: 1 })
      })()
    },
    [persistConfig, wizardResource],
  )

  const selectInSpaceImage = useCallback(
    (imageKey: string) => {
      setOperationError('')
      persistAndAdvance({
        ...cfg,
        source: V86WizardConfig_Source.EXISTING_IN_SPACE,
        imageObjectKey: imageKey,
        cdnSourceObjectKey: '',
      })
    },
    [cfg, persistAndAdvance, setOperationError],
  )

  const pickCdnEntry = useCallback(
    (cdnSrcKey: string) => {
      setOperationError('')
      setCatalogOpen(false)
      persistAndAdvance({
        ...cfg,
        source: V86WizardConfig_Source.LINK_FROM_CDN,
        imageObjectKey: V86_USER_IMAGE_OBJECT_KEY,
        cdnSourceObjectKey: cdnSrcKey,
        cdnId: cfg.cdnId ?? '',
      })
    },
    [cfg, persistAndAdvance, setOperationError],
  )

  return { catalogOpen, setCatalogOpen, selectInSpaceImage, pickCdnEntry }
}

interface UseV86FinalizeArgs {
  ready: boolean
  cfg: V86WizardConfig
  localName: string
  sessionPeerId: string
  objectKey: string
  cdnImage: V86Image | undefined
  persistDraftState: () => Promise<void>
  startCreation: (request: VmCreationRequest) => void
  setOperationError: (message: string) => void
}

/**
 * useV86Finalize validates the config, persists the draft, and starts VM
 * creation. Failures surface as the operation error and a toast.
 */
function useV86Finalize({
  ready,
  cfg,
  localName,
  sessionPeerId,
  objectKey,
  cdnImage,
  persistDraftState,
  startCreation,
  setOperationError,
}: UseV86FinalizeArgs) {
  const { spaceWorld } = SpaceContainerContext.useContext()
  const root = useResourceValue(useRootResource())
  const [creating, setCreating] = useState(false)

  const fail = useCallback(
    (message: string) => {
      setOperationError(message)
      toast.error(message)
    },
    [setOperationError],
  )

  const finalize = useCallback(async () => {
    if (!ready || creating || !localName.trim()) return
    const blocker = finalizeBlocker(cfg, cdnImage, sessionPeerId)
    if (blocker) {
      fail(blocker)
      return
    }

    setOperationError('')
    setCreating(true)
    try {
      await persistDraftState()
      startCreation(
        await buildVmCreationRequest({
          cfg,
          vmName: localName,
          sessionPeerId,
          wizardObjectKey: objectKey,
          root,
          cdnImage,
          spaceWorld,
        }),
      )
    } catch (err) {
      setCreating(false)
      const cause = err instanceof Error ? err.message : String(err)
      fail('VM creation could not start: ' + cause)
    }
  }, [
    ready,
    creating,
    localName,
    cfg,
    sessionPeerId,
    root,
    cdnImage,
    objectKey,
    spaceWorld,
    persistDraftState,
    startCreation,
    fail,
    setOperationError,
  ])

  const finalizeClick = useCallback(() => {
    void finalize()
  }, [finalize])

  return { creating, finalizeClick }
}

/** creationFailureMessage describes the failed creation stage for the user. */
function creationFailureMessage(stage: VmCreationStage): string {
  switch (stage) {
    case 'linking':
      return 'The image could not be linked. Check your connection and try again.'
    default:
      return 'The image is ready, but the VM could not be created. Try again.'
  }
}

interface VmCreationScreenProps {
  creation: Exclude<VmCreationState, { status: 'idle' | 'gone' }>
  onRetry: (request: VmCreationRequest) => void
}

/** VmCreationScreen shows the VM creation's progress, failure or result. */
function VmCreationScreen({ creation, onRetry }: VmCreationScreenProps) {
  const { request } = creation
  const failed = creation.status === 'failed'
  const stage = creation.status === 'done' ? 'ready' : creation.stage
  const handleRetry = useCallback(() => onRetry(request), [onRetry, request])

  return (
    <VmCreationProgressScreen
      progress={{ stage }}
      vmName={request.vmName}
      includesCdnLink={request.linkCdnImage}
      error={failed ? creationFailureMessage(stage) : undefined}
      onRetry={failed ? handleRetry : undefined}
    />
  )
}

/** OperationErrorAlert shows why VM creation could not proceed. */
function OperationErrorAlert({ message }: { message: string }) {
  return (
    <div
      className="border-destructive/15 bg-destructive/5 text-destructive rounded-lg border p-3 text-xs leading-relaxed"
      role="alert"
    >
      <div className="font-medium">VM could not be created</div>
      <div className="mt-0.5">{message}</div>
    </div>
  )
}

/**
 * VmV86WizardViewer is the wizard that creates a VM. Step 0 chooses the image:
 * one already in the Space, the image of the newest VM, or a published catalog
 * image. Step 1 names the VM and sets its memory. Finalize links the catalog
 * image when one was chosen, then creates the VM.
 */
export function VmV86WizardViewer({
  objectInfo,
  worldState,
}: ObjectViewerComponentProps) {
  const { spaceWorldResource } = SpaceContainerContext.useContext()
  const rootResource = useRootResource()

  const {
    cancel,
    configData,
    handleConfigDataChange,
    handleBack,
    handleCancel,
    handleUpdateName,
    localName,
    objectKey,
    persistDraftState,
    sessionPeerId,
    state,
    wizardGone,
    wizardResource,
  } = useWizardState({ objectInfo, worldState }, undefined)
  const cfg = useMemo(() => decodeConfig(configData), [configData])
  const [operationError, setOperationError] = useState('')

  useV86WizardStartupMarks(objectKey, !!wizardResource.value, state?.step)
  const {
    inSpaceImages,
    existingDefault,
    pending,
    failures,
    waiting,
    stopped,
  } = useV86WorldListings(spaceWorldResource)
  const { creation, startCreation } = useVmCreation()
  const { updateConfigDraft, persistConfig } = useV86ConfigWriter(
    wizardResource,
    handleConfigDataChange,
  )
  useV86Seed({
    ready: !!state,
    cfg,
    existingDefault,
    inSpaceImages,
    listingsPending: pending,
    persistConfig,
  })
  const cdnImageEntry = useDefaultCdnImage(rootResource, cfg, persistConfig)
  const cdnImage = selectedCdnImage(cfg, cdnImageEntry)
  const source = useV86SourceSelection({
    cfg,
    wizardResource,
    persistConfig,
    setOperationError,
  })
  const { creating, finalizeClick } = useV86Finalize({
    ready: !!state,
    cfg,
    localName,
    sessionPeerId,
    objectKey,
    cdnImage,
    persistDraftState,
    startCreation,
    setOperationError,
  })

  const handleMemoryChange = useCallback(
    (memoryMb: number) => {
      updateConfigDraft({ ...cfg, memoryMb })
    },
    [cfg, updateConfigDraft],
  )

  const handleCancelClick = useCallback(() => {
    void handleCancel()
  }, [handleCancel])

  // A creation refused because the wizard is gone, or one that failed once
  // another writer removed the wizard, can only be closed. While the creation
  // runs or once the commit lands, the wizard's absence is the creation's own
  // delete.
  if (
    creation.status === 'gone' ||
    (creation.status === 'failed' && wizardGone)
  ) {
    return <WizardGone wizardKey={objectKey} />
  }
  if (creation.status !== 'idle') {
    return <VmCreationScreen creation={creation} onRetry={startCreation} />
  }
  if (!state) {
    return (
      <WizardLoading
        wizardKey={objectKey}
        wizardGone={wizardGone}
        detail="Preparing the VM creation workflow."
      />
    )
  }

  const step = state.step ?? 0
  return (
    <>
      <WizardShell
        wizardKey={objectKey}
        icon={<LuMonitor />}
        title="New virtual machine"
        step={step}
        totalSteps={2}
        stepName={step === 0 ? 'Choose image' : 'Configure VM'}
        localName={localName}
        onUpdateName={handleUpdateName}
        onBack={() => void handleBack()}
        onCancel={handleCancelClick}
        cancel={cancel}
        nameLabel="VM name"
        namePlaceholder="e.g. debian-lab"
        nameStep={1}
        finish={wizardFinishView(
          creating ? { status: 'finishing' } : { status: 'idle' },
          wizardGone,
        )}
        creatingLabel="Starting VM creation…"
        onFinalize={finalizeClick}
        canFinalize={!finalizeBlocker(cfg, cdnImage, sessionPeerId)}
        finalizeStep={1}
      >
        {step === 0 && (
          <V86SourceStep
            cfg={cfg}
            existingDefault={existingDefault}
            inSpaceImages={inSpaceImages}
            pending={pending}
            failures={failures}
            waiting={waiting}
            stopped={stopped}
            onSelectInSpace={source.selectInSpaceImage}
            onOpenCatalog={() => source.setCatalogOpen(true)}
          />
        )}
        {step === 1 && (
          <V86ConfigStep
            cfg={cfg}
            memoryMb={cfg.memoryMb || DEFAULT_V86_MEMORY_MB}
            onMemoryChange={handleMemoryChange}
            inSpaceImages={inSpaceImages}
            cdnImage={cdnImage}
            existingDefault={existingDefault}
          />
        )}
        {operationError && <OperationErrorAlert message={operationError} />}
      </WizardShell>
      <V86CatalogDialog
        open={source.catalogOpen}
        onOpenChange={source.setCatalogOpen}
        cdnId={cfg.cdnId ?? ''}
        selectedKey={cfg.cdnSourceObjectKey ?? ''}
        onSelect={source.pickCdnEntry}
      />
    </>
  )
}
