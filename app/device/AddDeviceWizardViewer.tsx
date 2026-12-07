import { useCallback, useId, useMemo, useState, type ReactNode } from 'react'
import { isDesktop } from '@aptre/bldr'
import {
  LuCircleCheck,
  LuClipboardCheck,
  LuHardDrive,
  LuKeyRound,
  LuLogIn,
  LuServer,
  LuTerminal,
} from 'react-icons/lu'

import { useResourceValue } from '@aptre/bldr-sdk/hooks/useResource.js'
import { resourceContent } from '@aptre/bldr-sdk/hooks/index.js'
import {
  SpaceLinkCallback,
  SpaceLinkCompletionMode,
} from '@s4wave/sdk/provider/spacewave/spacewave.pb.js'
import { LocalSpaceLinkCompletion } from '@s4wave/sdk/session/local-session.pb.js'
import type { ObjectViewerComponentProps } from '@s4wave/web/object/object.js'
import { ViewerStatus } from '@s4wave/web/object/ViewerStatus.js'
import {
  SessionContext,
  SharedObjectContext,
  SpaceContext,
} from '@s4wave/web/contexts/contexts.js'
import { SpaceContainerContext } from '@s4wave/web/contexts/SpaceContainerContext.js'
import { LoadingCard } from '@s4wave/web/ui/loading/LoadingCard.js'
import { toast } from '@s4wave/web/ui/toaster.js'
import { CopyButton } from '@s4wave/web/ui/CopyButton.js'
import { Button } from '@s4wave/web/ui/button.js'
import { cn } from '@s4wave/web/style/utils.js'
import {
  SecretKindSSHPassword,
  SecretKindSSHPrivateKey,
  SecretKindSSHPassphrase,
  SSHPrivateKeyContentType,
  SSHTextCredentialContentType,
} from '@s4wave/sdk/secret/secret.js'
import type { Session } from '@s4wave/sdk/session/session.js'
import type { Space } from '@s4wave/sdk/space/space.js'
import type { IWorldState } from '@s4wave/sdk/world/world-state.js'
import {
  CreateSshHostOp,
  type SshHost,
  type SshHostCredentialRefs,
  type SshHostEndpoint,
  type SshHostKeyPin,
} from '@s4wave/sdk/sshhost/sshhost.pb.js'
import { useSessionInfo } from '@s4wave/web/hooks/useSessionInfo.js'
import { useWorldQuery } from '@s4wave/web/hooks/useWorldQuery.js'
import { useNavigate } from '@s4wave/web/router/router.js'

import { useWizardState } from '../wizard/useWizardState.js'
import {
  applyWizardMutations,
  useWizardFinish,
  WizardInputError,
} from '../wizard/wizard-finish.js'
import type {
  UseWizardStateResult,
  WizardCancelContext,
} from '../wizard/useWizardState.js'
import { WizardNameField } from '../wizard/WizardNameField.js'
import { WizardShell, type WizardAction } from '../wizard/WizardShell.js'
import { WizardField } from '../wizard/WizardField.js'
import { WizardTextareaField } from '../wizard/WizardTextareaField.js'
import { buildCreateSshHostTerminalOpData } from './terminal-action.js'
import {
  deriveSshHostKeys,
  objectExists,
  putKeyedSecret,
  sshHostSecretKeys,
  type SshHostKeys,
} from './ssh-host-keys.js'
import {
  findSshHostMade,
  PRED_WIZARD_SSH_HOST,
  PRED_WIZARD_SSH_TERMINAL,
  readSshHostsMade,
  type SshHostMade,
} from './ssh-host-made.js'
import { resolveSshRoute, type SshRoute } from './ssh-route.js'
import { useSshDelegates } from './useSshDelegates.js'
import { WizardLoading } from '@s4wave/app/wizard/WizardLoading.js'
import { CreateSshHostOpTypeID } from '@s4wave/sdk/sshhost/sshhost_typeid.pb.js'
import { CreateTerminalOpTypeID } from '@s4wave/sdk/terminal/terminal_typeid.pb.js'
import { ComputersDashboardTypeID } from '../../sdk/device/device_typeid.pb.js'

const DEFAULT_SSH_PORT = 22
const DEVICE_LOCAL_COMPLETION_PREFIX = 'spacelink-local-v1:'
const DEVICE_APPROVAL_CLOUD_REQUIRED =
  'Device linking requires a Spacewave Cloud session. Sign in or create an account to continue.'
// DEVICE_KEY_MISSING is the error for refusing an approval from a responder
// too old to report the key the approved Device takes.
const DEVICE_KEY_MISSING =
  'This Spacewave version did not report the Device key. Update Spacewave and approve the ticket again.'
const INSTALL_AGENT_UNAVAILABLE =
  'Install Agent is unavailable until secure bootstrap is configured.'

const noSshHostsMade: SshHostMade[] = []

type AddDeviceWizardMode = 'spacelink' | 'ssh'
type SshAuthMode = 'password' | 'private-key'
type SshSetupMode = 'host' | 'install-agent'

interface SshHostWizardConfig {
  host?: string
  port?: number
  username?: string
  authMode?: SshAuthMode
  setupMode?: SshSetupMode
  hostKeyAlgorithm?: string
  hostKeyFingerprint?: string
  hostKeyPublicKey?: string
}

interface SshCredentialDraft {
  password: string
  privateKey: string
  passphrase: string
}

interface AddDeviceWizardConfig {
  mode?: AddDeviceWizardMode
  ticket?: string
  completion?: string
  // deviceKey is the World key the approved device's Device object takes once
  // the device joins, as the approval reported the key.
  deviceKey?: string
  preview?: {
    label?: string
    agentPeerId?: string
    targetHint?: string
    expiresAt?: string
  }
  ssh?: SshHostWizardConfig
  // secretObjectKeys are the credential Secret keys a Finish press recorded
  // before creating them, so Cancel can delete the ones no SSH Host references.
  secretObjectKeys?: string[]
}

export { AddDeviceWizardTypeID } from './add-device-wizard.js'

// deviceCommands builds the shell commands the wizard shows for pairing a
// device named name into the shared object, and for completing the pairing.
function deviceCommands(
  name: string,
  sharedObjectId: string,
  completion: string,
) {
  return {
    setupCommand: buildSetupCommand(name, sharedObjectId),
    installSetupCommand: buildInstallSetupCommand(name, sharedObjectId),
    completeCommand: completion
      ? `spacewave device complete --completion ${quoteShellArg(completion)}`
      : 'spacewave device complete --completion <completion>',
  }
}

// useSshHostMade watches the SSH Hosts the wizard already created through its
// links and returns the one for this label and endpoint, so a press after a
// failed Finish, a reload or in another tab reuses it.
function useSshHostMade(
  spaceWorldResource: Parameters<typeof useWorldQuery>[0],
  wizardKey: string,
  label: string,
  sshConfig: SshHostWizardConfig,
): SshHostMade | undefined {
  const madeResource = useWorldQuery(
    spaceWorldResource,
    (world, signal) => readSshHostsMade(world, wizardKey, signal),
    [wizardKey],
  )
  const made = resourceContent(madeResource) ?? noSshHostsMade
  return useMemo(
    () => findSshHostMade(made, label, sshEndpoint(sshConfig)),
    [made, label, sshConfig],
  )
}

// useAddDeviceWizardController owns wizard persistence, approval, and SSH
// object creation.
function useAddDeviceWizardController(props: ObjectViewerComponentProps) {
  const space = useResourceValue(SpaceContext.useContext())
  const beforeCancel = useCallback(
    (wizard: WizardCancelContext) => deleteUnnamedSshSecrets(space, wizard),
    [space],
  )
  const ws = useWizardState(props, undefined, { beforeCancel })
  const { state } = ws
  const currentStep = state?.step ?? 0
  const session = useResourceValue(SessionContext.useContext()) as
    | Session
    | undefined
  const {
    sessionInfo,
    providerId,
    loading: sessionInfoLoading,
    supportsDeviceApproval,
  } = useSessionInfo(session)
  const sharedObject = useResourceValue(SharedObjectContext.useContext())
  const sharedObjectId = sharedObject?.meta.sharedObjectId ?? ''
  const { spaceWorldResource } = SpaceContainerContext.useContext()
  const navigate = useNavigate()
  const handleSignIn = useCallback(() => {
    navigate({ path: '/login' })
  }, [navigate])
  const [busy, setBusy] = useState(false)
  const [approvalError, setApprovalError] = useState('')
  const [operationError, setOperationError] = useState('')
  const [openingStep, setOpeningStep] = useState(false)
  const isOpeningStep = openingStep && currentStep === 0
  const [sshCredentialDraft, setSshCredentialDraft] =
    useState<SshCredentialDraft>({
      password: '',
      privateKey: '',
      passphrase: '',
    })
  const config = useMemo(() => decodeConfig(ws.configData), [ws.configData])
  const mode = config.mode ?? 'spacelink'
  const sshConfig = useMemo(() => config.ssh ?? {}, [config.ssh])
  const sshAuthMode = sshConfig.authMode ?? 'password'
  const sshSetupMode = sshConfig.setupMode ?? 'host'
  const isSshInstallMode = mode === 'ssh' && sshSetupMode === 'install-agent'
  const sshDelegates = useSshDelegates(spaceWorldResource)
  const sshRoute = useMemo(
    () => resolveSshRoute(isDesktop, sshDelegates),
    [sshDelegates],
  )
  const ticket = config.ticket ?? ''
  const completion = config.completion ?? ''
  const deviceKey = config.deviceKey ?? ''
  const { setupCommand, installSetupCommand, completeCommand } = deviceCommands(
    ws.localName || 'Device',
    sharedObjectId,
    completion,
  )
  const computersResource = useWorldQuery(
    spaceWorldResource,
    async (world, signal) => {
      const dashboards = await world.listObjectsWithType(
        ComputersDashboardTypeID,
        signal,
      )
      if (!deviceKey) return { dashboards, deviceJoined: false }
      using device = await world.getObject(deviceKey, signal)
      return { dashboards, deviceJoined: !!device }
    },
    [deviceKey],
  )
  const computers = resourceContent(computersResource)
  const dashboardKey = computers?.dashboards[0] ?? ''
  const deviceJoin = deviceJoinState(deviceKey, computers?.deviceJoined)

  // Finish moves the Space index off the wizard before deleting the wizard, so
  // Finish waits until the World has said which Computers dashboard replaces
  // the wizard.
  const computersKnown = computers !== null

  const sshLabel = (ws.localName || state?.name || 'SSH Host').trim()
  const sshHostMade = useSshHostMade(
    spaceWorldResource,
    ws.objectKey,
    sshLabel,
    sshConfig,
  )

  // Save a config edit locally and on the wizard object.
  const handleConfigUpdate = useCallback(
    async (next: AddDeviceWizardConfig, step?: number) => {
      ws.handleConfigDataChange(encodeConfig(next))
      const handle = ws.wizardResource.value
      if (!handle) return
      const update: { configData: Uint8Array; step?: number } = {
        configData: encodeConfig(next),
      }
      if (step !== undefined) update.step = step
      await handle.updateState(update)
    },
    [ws],
  )

  const handleModeChange = useCallback(
    (mode: AddDeviceWizardMode) => {
      ws.handleConfigDataChange(encodeConfig({ ...config, mode }))
    },
    [config, ws],
  )

  const handleTicketChange = useCallback(
    (value: string) => {
      ws.handleConfigDataChange(
        encodeConfig({ ...config, mode, ticket: value }),
      )
    },
    [config, mode, ws],
  )

  const handleSshConfigChange = useCallback(
    (patch: Partial<SshHostWizardConfig>) => {
      if (patch.setupMode && patch.setupMode !== 'host') {
        setOperationError(INSTALL_AGENT_UNAVAILABLE)
        toast.error(INSTALL_AGENT_UNAVAILABLE)
        return
      }
      ws.handleConfigDataChange(
        encodeConfig({
          ...config,
          mode: 'ssh',
          ssh: { ...sshConfig, ...patch },
        }),
      )
    },
    [config, sshConfig, ws],
  )

  const handleNameNext = useCallback(async () => {
    const handle = ws.wizardResource.value
    if (!handle) {
      setOperationError('Device setup is still loading. Try again.')
      return
    }
    setOperationError('')
    setOpeningStep(true)
    try {
      await ws.persistDraftState()
      await handle.updateState({ step: 1 })
    } catch {
      setOpeningStep(false)
      setOperationError(
        mode === 'ssh'
          ? 'SSH setup could not be opened. Try again.'
          : 'Device setup could not be opened. Try again.',
      )
    }
  }, [mode, ws])

  // Finish for a linked device creates nothing: it moves a Space index that
  // references the wizard to the Computers dashboard and deletes the wizard in
  // one list, then opens the device.
  const finish = useWizardFinish(ws)
  const handleFinishSpaceLink = useCallback(async () => {
    if (!state || !computersKnown) return
    setOperationError('')
    await finish.finish(
      async () => {
        await ws.persistDraftState()
        // The device was paired before Finish, so it opens even when the
        // wizard is already gone. Until the device joins, the Computers
        // dashboard opens in the device's place, and lists the device once
        // the device joins.
        return {
          creates: [],
          target: {
            openKey: deviceJoin === 'joined' ? deviceKey : dashboardKey,
            indexPath: dashboardKey,
          },
          targetMade: true,
        }
      },
      (target) => {
        if (target.openKey) ws.navigateToObjects([target.openKey])
      },
    )
  }, [computersKnown, dashboardKey, deviceJoin, deviceKey, finish, state, ws])

  // readSshHostMade reads the SSH Host this wizard made for the label and
  // endpoint, with its terminal, or undefined when none landed.
  const readSshHostMade = useCallback(
    async (label: string, endpoint: SshHostEndpoint) =>
      findSshHostMade(
        await readSshHostsMade(ws.spaceWorld, ws.objectKey),
        label,
        endpoint,
      ),
    [ws],
  )

  // createSshHost writes the credential Secrets, then the SSH Host with the
  // wizard's link to it in one list, all under keys derived from the wizard,
  // label and endpoint. A host another tab landed first under those keys is
  // returned in place of this press's host.
  const createSshHost = useCallback(
    async (label: string, endpoint: SshHostEndpoint): Promise<SshHostMade> => {
      if (!space) throw new Error('Space resource is not ready')
      const readerPublicKeyPem =
        sessionInfo?.cryptoInfo?.publicKeyPem?.trim() ?? ''
      if (!readerPublicKeyPem) {
        throw new Error('Session public key is not available')
      }

      // A host at the derived key that this wizard does not link was made
      // by an earlier wizard under the same key. Take the next keys.
      let keys = await deriveSshHostKeys(ws.objectKey, label, endpoint)
      for (
        let round = 1;
        await objectExists(ws.spaceWorld, keys.host);
        round++
      ) {
        const made = await readSshHostMade(label, endpoint)
        if (made) return made
        keys = await deriveSshHostKeys(ws.objectKey, label, endpoint, round)
      }

      // Record the Secret keys before creating them, so a Cancel after a
      // press that fails part way deletes the Secrets no host references.
      const recorded = config.secretObjectKeys ?? []
      const recordedSet = new Set(recorded)
      const added = sshHostSecretKeys(keys).filter(
        (key) => !recordedSet.has(key),
      )
      if (added.length) {
        const handle = ws.wizardResource.value
        if (!handle)
          throw new Error('Device setup is still loading. Try again.')
        const configData = encodeConfig({
          ...config,
          secretObjectKeys: [...recorded, ...added],
        })
        ws.handleConfigDataChange(configData)
        await handle.updateState({ configData })
      }

      const timestamp = new Date()
      const credentials = await createSshCredentialSecrets({
        space,
        label,
        config: sshConfig,
        draft: sshCredentialDraft,
        world: ws.spaceWorld,
        readerPublicKeyPem,
        keys,
      })
      const hostKeyPins = buildSshHostKeyPins(
        sshConfig,
        ws.sessionPeerId,
        timestamp,
      )
      const host: SshHost = {
        label,
        endpoint,
        credentials,
        hostKeyPins,
        createdAt: timestamp,
        updatedAt: timestamp,
      }
      try {
        await applyWizardMutations(ws.spaceWorld, ws.sessionPeerId, [
          {
            kind: 'op',
            opId: CreateSshHostOpTypeID,
            opData: CreateSshHostOp.toBinary({
              objectKey: keys.host,
              label,
              endpoint,
              credentials,
              hostKeyPins,
              timestamp,
            }),
          },
          {
            kind: 'link',
            subjectKey: ws.objectKey,
            predicate: PRED_WIZARD_SSH_HOST,
            objectKey: keys.host,
          },
        ])
      } catch (err) {
        // The create is refused when another tab landed the host first.
        const made = await readSshHostMade(label, endpoint)
        if (made) return made
        throw err
      }
      return { host, hostObjectKey: keys.host, terminalObjectKey: '' }
    },
    [
      config,
      readSshHostMade,
      sessionInfo?.cryptoInfo?.publicKeyPem,
      space,
      sshConfig,
      sshCredentialDraft,
      ws,
    ],
  )

  // createSshHostTerminal creates the terminal that opens the host, under a
  // key derived from the host's key, with the wizard's link to the terminal in
  // one list, and returns its key, or an empty key when the host has no
  // terminal. A terminal another tab landed first is returned in place of this
  // one.
  const createSshHostTerminal = useCallback(
    async (made: SshHostMade, label: string, endpoint: SshHostEndpoint) => {
      const terminal = await buildCreateSshHostTerminalOpData({
        host: made.host,
        hostObjectKey: made.hostObjectKey,
        world: ws.spaceWorld,
        objectKey: `${made.hostObjectKey}-terminal`,
        delegateDeviceObjectKey:
          sshRoute.kind === 'delegated' ? sshRoute.deviceObjectKey : undefined,
        delegateDevicePeerId:
          sshRoute.kind === 'delegated' ? sshRoute.devicePeerId : undefined,
      })
      if (!terminal) return ''
      try {
        await applyWizardMutations(ws.spaceWorld, ws.sessionPeerId, [
          { kind: 'op', opId: CreateTerminalOpTypeID, opData: terminal.opData },
          {
            kind: 'link',
            subjectKey: ws.objectKey,
            predicate: PRED_WIZARD_SSH_TERMINAL,
            objectKey: terminal.objectKey,
          },
        ])
      } catch (err) {
        const landed = (await readSshHostMade(label, endpoint))
          ?.terminalObjectKey
        if (landed) return landed
        throw err
      }
      return terminal.objectKey
    },
    [readSshHostMade, sshRoute, ws],
  )

  // Adding an SSH Host writes its credential Secrets and host, then reads
  // the World to build the terminal, so the operation cannot be one list. Each
  // create commits with the wizard's link to what it made, under a key derived
  // from the wizard and what the person entered, so a press reads the links
  // first and carries on from the step that has not landed, whether after a
  // failed Finish, a reload or in another tab. A host the person entered
  // differently is new, and the one made before stays.
  const handleCreateSshHost = useCallback(async () => {
    if (!state || !computersKnown) return
    setOperationError('')
    await finish.finish(
      async () => {
        const endpoint = sshEndpoint(sshConfig)
        let made = await readSshHostMade(sshLabel, endpoint)
        if (!made) {
          const error = getSshCreateError(sshConfig, sshCredentialDraft)
          if (error) throw new WizardInputError(error)
          made = await createSshHost(sshLabel, endpoint)
        }
        const terminalObjectKey =
          sshRoute.kind === 'none'
            ? ''
            : made.terminalObjectKey ||
              (await createSshHostTerminal(made, sshLabel, endpoint))
        // The host and terminal exist before the list, so they open even
        // when the wizard is already gone.
        return {
          creates: [],
          target: {
            openKey: terminalObjectKey || made.hostObjectKey,
            indexPath: dashboardKey,
          },
          targetMade: true,
        }
      },
      (target) => {
        toast.success(
          sshRoute.kind === 'none' ? 'SSH Host saved' : 'SSH Host added',
        )
        ws.navigateToObjects([target.openKey])
      },
    )
  }, [
    computersKnown,
    createSshHost,
    createSshHostTerminal,
    dashboardKey,
    finish,
    readSshHostMade,
    sshConfig,
    sshCredentialDraft,
    sshLabel,
    sshRoute.kind,
    state,
    ws,
  ])

  const handleFinalize = useCallback(() => {
    if (isSshInstallMode) {
      setOperationError(INSTALL_AGENT_UNAVAILABLE)
      toast.error(INSTALL_AGENT_UNAVAILABLE)
      return
    }
    if (mode === 'ssh') {
      void handleCreateSshHost()
      return
    }
    void handleFinishSpaceLink()
  }, [handleCreateSshHost, handleFinishSpaceLink, isSshInstallMode, mode])

  // Cancel stays available while the computers read is unknown: it then clears
  // a Space index that references the wizard instead of waiting for the
  // dashboard, since an empty index opens the object list and never references
  // a deleted object.
  const handleCancel = useCallback(() => {
    void ws.handleCancel(dashboardKey)
  }, [dashboardKey, ws])

  return {
    approvalError,
    busy,
    completeCommand,
    completion,
    computersKnown,
    computersResource,
    config,
    currentStep,
    deviceJoin,
    finish: finish.state,
    handleCancel,
    handleConfigUpdate,
    handleFinalize,
    handleModeChange,
    handleNameNext,
    handleSignIn,
    handleSshConfigChange,
    handleTicketChange,
    isOpeningStep,
    isSshInstallMode,
    installSetupCommand,
    mode,
    operationError,
    providerId,
    session,
    sessionInfoLoading,
    setApprovalError,
    setBusy,
    setOpeningStep,
    setOperationError,
    setSshCredentialDraft,
    setupCommand,
    sharedObjectId,
    sshAuthMode,
    sshConfig,
    sshCredentialDraft,
    sshHostMade,
    sshRoute,
    sshSetupMode,
    state,
    supportsDeviceApproval,
    ticket,
    ws,
  }
}

type AddDeviceWizardController = ReturnType<typeof useAddDeviceWizardController>

// AddDeviceWizardSteps renders the connection-specific step bodies from the
// controller projection.
function AddDeviceWizardSteps({
  controller,
}: {
  controller: AddDeviceWizardController
}) {
  const {
    approvalError,
    busy,
    completeCommand,
    config,
    currentStep,
    deviceJoin,
    handleConfigUpdate,
    handleModeChange,
    handleSignIn,
    handleSshConfigChange,
    handleTicketChange,
    isOpeningStep,
    installSetupCommand,
    mode,
    operationError,
    providerId,
    session,
    sessionInfoLoading,
    setApprovalError,
    setBusy,
    setSshCredentialDraft,
    setupCommand,
    sharedObjectId,
    sshAuthMode,
    sshConfig,
    sshCredentialDraft,
    sshHostMade,
    sshRoute,
    sshSetupMode,
    supportsDeviceApproval,
    ticket,
    ws,
  } = controller

  return (
    <>
      {currentStep === 0 && (
        <section className="@pane-md:grid-cols-2 grid grid-cols-1 gap-2">
          <ModeButton
            active={mode === 'spacelink'}
            icon={<LuHardDrive className="size-3.5" />}
            label="Managed Device"
            detail="Install Spacewave for persistent status, policy, and capabilities. 3 steps"
            onClick={() => handleModeChange('spacelink')}
          />
          <ModeButton
            active={mode === 'ssh'}
            icon={<LuServer className="size-3.5" />}
            label="SSH Host"
            detail="Connect on demand over SSH without installing an agent. 2 steps"
            onClick={() => handleModeChange('ssh')}
          />
        </section>
      )}
      {currentStep === 1 && (
        <>
          {mode === 'spacelink' && (
            <section className="space-y-3">
              <SpaceLinkApprovalPanel
                supported={supportsDeviceApproval}
                loading={sessionInfoLoading}
                sharedObjectId={sharedObjectId}
                onSignIn={handleSignIn}
                config={config}
                ticket={ticket}
                setupCommand={setupCommand}
                installSetupCommand={installSetupCommand}
                busy={busy}
                error={approvalError}
                onTicketChange={(value) => {
                  setApprovalError('')
                  handleTicketChange(value)
                }}
                onApprove={() => {
                  setApprovalError('')
                  void approveTicket({
                    ws,
                    sharedObjectId,
                    ticket,
                    config,
                    session,
                    providerId,
                    setBusy,
                    setError: setApprovalError,
                    persist: handleConfigUpdate,
                  })
                }}
              />
            </section>
          )}
          {mode === 'ssh' && (
            <section className="space-y-3">
              <SshRouteBanner route={sshRoute} />
              <SshHostSetupForm
                config={sshConfig}
                credentialDraft={sshCredentialDraft}
                made={sshHostMade}
                authMode={sshAuthMode}
                setupMode={sshSetupMode}
                onConfigChange={handleSshConfigChange}
                onCredentialChange={(patch) =>
                  setSshCredentialDraft((prev) => ({ ...prev, ...patch }))
                }
              />
            </section>
          )}
        </>
      )}
      {mode === 'spacelink' && currentStep === 2 && (
        <section className="space-y-3">
          <div className="border-brand/20 bg-brand/5 rounded-lg border p-3.5">
            <div
              className="text-foreground flex items-center gap-2 text-sm font-medium"
              role="status"
            >
              <LuCircleCheck className="size-4" />
              {deviceJoinCopy(deviceJoin, config.preview?.label).title}
            </div>
            <p className="text-foreground-alt/70 mt-1 text-xs leading-relaxed">
              {deviceJoinCopy(deviceJoin, config.preview?.label).detail}
            </p>
          </div>
          {deviceJoin !== 'joined' && (
            <CommandPanel
              title="Complete setup"
              command={completeCommand}
              icon={<LuTerminal className="size-3.5" />}
            />
          )}
        </section>
      )}
      <ComputersReadStatus controller={controller} />
      {(operationError || isOpeningStep) && (
        <div
          className={cn(
            'rounded-lg border p-3 text-xs leading-relaxed',
            operationError
              ? 'border-destructive/15 bg-destructive/5 text-destructive'
              : 'border-brand/20 bg-brand/5 text-foreground-alt/80',
          )}
          role={operationError ? 'alert' : 'status'}
        >
          {operationError ||
            (mode === 'ssh' ? 'Opening SSH setup…' : 'Preparing Device setup…')}
        </div>
      )}
    </>
  )
}

// DeviceJoinState is where the approved device stands on the Finish step:
// approved before approvals reported its key (unknown), approved and not yet
// enrolled in this Space (waiting), or enrolled (joined).
type DeviceJoinState = 'unknown' | 'waiting' | 'joined'

// deviceJoinState derives the join state from the approved key and whether the
// World holds an object at it.
function deviceJoinState(
  deviceKey: string,
  joined: boolean | undefined,
): DeviceJoinState {
  if (!deviceKey) return 'unknown'
  return joined ? 'joined' : 'waiting'
}

// deviceJoinCopy returns what the Finish step says in each join state, with
// the next step for the person.
function deviceJoinCopy(
  join: DeviceJoinState,
  label: string | undefined,
): { title: string; detail: string } {
  const name = label || 'the Device'
  if (join === 'joined') {
    return { title: `${name} joined`, detail: 'Finish opens it.' }
  }
  const detail = `Run this command on ${name}. Finish opens Computers, which lists ${name} once it joins.`
  if (join === 'waiting') {
    return { title: `Waiting for ${name} to join`, detail }
  }
  return { title: 'Approval ready', detail }
}

interface WizardCopy {
  steps: readonly string[]
  nameLabel: string
  createLabel: string
  creatingLabel: string
  nextBusyLabel: string
}

function SshRouteBanner({ route }: { route: SshRoute }) {
  if (route.kind === 'none') {
    return (
      <div
        className="border-foreground/8 bg-background-card/30 text-foreground-alt/80 rounded-lg border p-3 text-xs leading-relaxed"
        role="status"
      >
        {route.reason} Saving stores the SSH Host and credentials without
        opening a terminal.
      </div>
    )
  }
  if (route.kind === 'delegated') {
    return (
      <div
        className="border-foreground/8 bg-background-card/30 text-foreground-alt/80 rounded-lg border p-3 text-xs leading-relaxed"
        role="status"
      >
        SSH connects through {route.deviceLabel}.
      </div>
    )
  }
  return null
}

// sshSteps and deviceSteps name the steps of each connection mode.
const sshSteps = ['Connection', 'SSH host'] as const
const deviceSteps = ['Connection', 'Set up Device', 'Finish'] as const

/** wizardCopy returns the step names and labels for the connection mode and step. */
function wizardCopy(
  mode: AddDeviceWizardMode,
  isSshInstallMode: boolean,
  deviceJoin: DeviceJoinState,
  sshRoute?: SshRoute,
): WizardCopy {
  if (mode === 'ssh') {
    const canOpenTerminal = sshRoute ? sshRoute.kind !== 'none' : true
    return {
      steps: sshSteps,
      nameLabel: 'Host name',
      createLabel: isSshInstallMode
        ? 'Install Agent unavailable'
        : canOpenTerminal
          ? 'Add SSH Host and open terminal'
          : 'Save SSH Host',
      creatingLabel: isSshInstallMode
        ? 'Install Agent unavailable'
        : canOpenTerminal
          ? 'Adding SSH Host and opening terminal…'
          : 'Saving SSH Host…',
      nextBusyLabel: 'Opening SSH setup…',
    }
  }
  return {
    steps: deviceSteps,
    nameLabel: 'Device name',
    createLabel: deviceJoin === 'joined' ? 'Open Device' : 'Open Computers',
    creatingLabel:
      deviceJoin === 'joined' ? 'Opening Device…' : 'Opening Computers…',
    nextBusyLabel: 'Preparing Device setup…',
  }
}

// ComputersReadStatus tells the finishing step what Finish waits on: the read
// of the Space's Computers dashboard and the approved Device, or the read's
// failure with Retry. ComputersReadStatus shows only on the finishing step,
// and nothing once the read is known.
function ComputersReadStatus({
  controller,
}: {
  controller: AddDeviceWizardController
}) {
  const { computersResource: resource, currentStep, mode } = controller
  if (currentStep !== (mode === 'ssh' ? 1 : 2)) return null
  if (resource.error) {
    return (
      <ViewerStatus
        state="failed"
        message={`Could not read the Space's computers: ${resource.error.message}`}
        retry={resource.retry}
      />
    )
  }
  if (resource.value === null) {
    return (
      <ViewerStatus state="waiting" what="the Space's computers" rows={0} />
    )
  }
  return null
}

// addDeviceAction returns the step's forward action: Next from the name and
// connection, Finish on the mode's last step, and none while the Device
// setup step waits for the Device.
function addDeviceAction(
  controller: AddDeviceWizardController,
  copy: WizardCopy,
): WizardAction {
  const {
    completion,
    computersKnown,
    currentStep,
    handleFinalize,
    handleNameNext,
    isOpeningStep,
    isSshInstallMode,
    mode,
    sshConfig,
    sshCredentialDraft,
    sshHostMade,
    ws,
  } = controller
  if (currentStep === 0) {
    return {
      kind: 'next',
      onNext: () => void handleNameNext(),
      ready: !!(ws.localName || 'Device').trim(),
      busy: isOpeningStep,
      busyLabel: copy.nextBusyLabel,
    }
  }
  if (currentStep !== (mode === 'ssh' ? 1 : 2)) return { kind: 'none' }
  return {
    kind: 'finish',
    onFinish: handleFinalize,
    ready:
      computersKnown &&
      (mode === 'ssh'
        ? !isSshInstallMode &&
          (!!sshHostMade || !getSshCreateError(sshConfig, sshCredentialDraft))
        : !!completion),
    label: copy.createLabel,
    busyLabel: copy.creatingLabel,
  }
}

// AddDeviceWizardContent selects the loading state and configures the shared
// wizard shell.
function AddDeviceWizardContent({
  controller,
}: {
  controller: AddDeviceWizardController
}) {
  const {
    currentStep,
    deviceJoin,
    finish,
    handleCancel,
    isSshInstallMode,
    mode,
    setOpeningStep,
    setOperationError,
    sshRoute,
    state,
    ws,
  } = controller

  if (!state) {
    return (
      <WizardLoading
        wizardKey={ws.objectKey}
        wizardGone={ws.wizardGone}
        title="Loading Add Device"
        detail="Preparing the Device setup wizard."
      />
    )
  }

  const copy = wizardCopy(mode, isSshInstallMode, deviceJoin, sshRoute)
  return (
    <WizardShell
      wizardKey={ws.objectKey}
      icon={<LuHardDrive />}
      title="Add Device"
      steps={copy.steps}
      step={currentStep}
      onBack={() => {
        setOpeningStep(false)
        setOperationError('')
        void ws.handleBack()
      }}
      onCancel={handleCancel}
      cancel={ws.cancel}
      finish={finish}
      action={addDeviceAction(controller, copy)}
      width={mode === 'ssh' ? 'wide' : 'default'}
    >
      {currentStep === 0 && (
        <WizardNameField
          label={copy.nameLabel}
          value={ws.localName || 'Device'}
          onChange={ws.handleUpdateName}
          placeholder="Build server"
        />
      )}
      <AddDeviceWizardSteps controller={controller} />
    </WizardShell>
  )
}

export function AddDeviceWizardViewer(props: ObjectViewerComponentProps) {
  const controller = useAddDeviceWizardController(props)
  return <AddDeviceWizardContent controller={controller} />
}

function ModeButton({
  active,
  icon,
  label,
  detail,
  onClick,
}: {
  active: boolean
  icon: ReactNode
  label: string
  detail: string
  onClick: () => void
}) {
  return (
    <button
      type="button"
      aria-pressed={active}
      onClick={onClick}
      className={cn(
        'flex min-w-0 items-center gap-3 rounded-lg border p-3 text-left transition-all duration-150',
        active
          ? 'border-brand/30 bg-brand/10 text-foreground'
          : 'border-foreground/10 bg-background-card/30 text-foreground-alt hover:border-foreground/20 hover:bg-background-card/50',
      )}
    >
      <span className="bg-foreground/5 flex size-7 shrink-0 items-center justify-center rounded-md">
        {icon}
      </span>
      <span className="min-w-0">
        <span className="block truncate text-sm font-medium">{label}</span>
        <span className="text-foreground-alt/70 block text-xs leading-relaxed">
          {detail}
        </span>
      </span>
    </button>
  )
}

const sshCardClassName =
  'border-foreground/6 bg-background-card/30 rounded-lg border p-3.5'

/** hostKeyTrustMode describes how the host key of the SSH host is verified. */
function hostKeyTrustMode(config: SshHostWizardConfig): string {
  const fingerprint = config.hostKeyFingerprint?.trim()
  return fingerprint ? `Pinned to ${fingerprint}` : 'Ask on first connection'
}

// SshHostSetupForm edits the SSH Host to add. When the label and endpoint
// match a host this wizard already created, its credentials are already
// stored, so a note naming the host replaces the credential fields.
function SshHostSetupForm({
  config,
  credentialDraft,
  made,
  authMode,
  setupMode,
  onConfigChange,
  onCredentialChange,
}: {
  config: SshHostWizardConfig
  credentialDraft: SshCredentialDraft
  made?: SshHostMade
  authMode: SshAuthMode
  setupMode: SshSetupMode
  onConfigChange: (patch: Partial<SshHostWizardConfig>) => void
  onCredentialChange: (patch: Partial<SshCredentialDraft>) => void
}) {
  return (
    <section className="space-y-3">
      <SshEndpointCard config={config} onConfigChange={onConfigChange} />
      {made ? (
        <SshHostMadeCard made={made} />
      ) : (
        <SshCredentialCard
          authMode={authMode}
          credentialDraft={credentialDraft}
          onConfigChange={onConfigChange}
          onCredentialChange={onCredentialChange}
        />
      )}
      <SshHostKeyTrustCard config={config} onConfigChange={onConfigChange} />
      <SshSetupModeCard setupMode={setupMode} onConfigChange={onConfigChange} />
      <SshReviewCard config={config} authMode={authMode} />
    </section>
  )
}

// SshHostMadeCard says this wizard already added the SSH Host on the form,
// and that Finish opens it rather than adding another.
function SshHostMadeCard({ made }: { made: SshHostMade }) {
  return (
    <div className={sshCardClassName} role="status">
      <div className="text-foreground flex items-center gap-2 text-xs font-medium">
        <LuCircleCheck className="size-3.5" />
        SSH Host already added
      </div>
      <p className="text-foreground-alt/70 mt-1 text-xs leading-relaxed">
        {made.host.label || made.hostObjectKey} was added with its credentials.
        Finish opens it. Change the host, port or user to add a different one.
      </p>
    </div>
  )
}

/** SshEndpointCard edits the host, port, and user of the SSH endpoint. */
function SshEndpointCard({
  config,
  onConfigChange,
}: {
  config: SshHostWizardConfig
  onConfigChange: (patch: Partial<SshHostWizardConfig>) => void
}) {
  const port = normalizeSshPort(config.port)
  const hostError = !config.host?.trim() ? 'Host is required.' : ''
  const userError = !config.username?.trim() ? 'User is required.' : ''
  const portError =
    port < 1 || port > 65535 ? 'Port must be between 1 and 65535.' : ''

  return (
    <div className={sshCardClassName}>
      <div className="text-foreground mb-2 flex items-center gap-1.5 text-xs font-medium">
        <LuServer className="size-3.5" />
        SSH Endpoint
      </div>
      <div className="sm:grid-cols-device grid gap-2">
        <WizardField
          label="Host"
          value={config.host ?? ''}
          onChange={(e) => onConfigChange({ host: e.target.value })}
          placeholder="host.example.com"
          error={hostError}
        />
        <WizardField
          label="Port"
          type="number"
          min={1}
          max={65535}
          value={String(port)}
          onChange={(e) =>
            onConfigChange({ port: parsePortInput(e.target.value) })
          }
          aria-label="SSH port"
          error={portError}
        />
        <WizardField
          label="User"
          value={config.username ?? ''}
          onChange={(e) => onConfigChange({ username: e.target.value })}
          placeholder="user"
          error={userError}
        />
      </div>
    </div>
  )
}

/** SshCredentialCard picks the auth mode and edits its password or private key. */
function SshCredentialCard({
  authMode,
  credentialDraft,
  onConfigChange,
  onCredentialChange,
}: {
  authMode: SshAuthMode
  credentialDraft: SshCredentialDraft
  onConfigChange: (patch: Partial<SshHostWizardConfig>) => void
  onCredentialChange: (patch: Partial<SshCredentialDraft>) => void
}) {
  const credentialError =
    authMode === 'private-key' && !credentialDraft.privateKey.trim()
      ? 'Private key is required.'
      : ''

  return (
    <div className={sshCardClassName}>
      <div className="text-foreground mb-2 flex items-center gap-1.5 text-xs font-medium">
        <LuKeyRound className="size-3.5" />
        SSH Credential
      </div>
      <div className="mb-3 grid grid-cols-2 gap-2">
        <AuthModeButton
          active={authMode === 'password'}
          label="Password"
          onClick={() => onConfigChange({ authMode: 'password' })}
        />
        <AuthModeButton
          active={authMode === 'private-key'}
          label="Private Key"
          onClick={() => onConfigChange({ authMode: 'private-key' })}
        />
      </div>
      {authMode === 'password' ? (
        <WizardField
          label="Password"
          type="password"
          value={credentialDraft.password}
          onChange={(e) => onCredentialChange({ password: e.target.value })}
          placeholder="SSH password"
          help="Leave blank if the host accepts an empty password or requires no authentication."
        />
      ) : (
        <div className="space-y-2">
          <WizardTextareaField
            label="Private key"
            value={credentialDraft.privateKey}
            onChange={(e) => onCredentialChange({ privateKey: e.target.value })}
            placeholder="-----BEGIN OPENSSH PRIVATE KEY-----"
            className="min-h-28"
            error={credentialError}
          />
          <WizardField
            label="Passphrase"
            type="password"
            value={credentialDraft.passphrase}
            onChange={(e) => onCredentialChange({ passphrase: e.target.value })}
            placeholder="Private key passphrase (optional)"
            help="Optional for unencrypted private keys."
          />
        </div>
      )}
    </div>
  )
}

/** SshHostKeyTrustCard edits the optional pinned host key. */
function SshHostKeyTrustCard({
  config,
  onConfigChange,
}: {
  config: SshHostWizardConfig
  onConfigChange: (patch: Partial<SshHostWizardConfig>) => void
}) {
  return (
    <details className={sshCardClassName}>
      <summary className="text-foreground flex cursor-pointer items-center justify-between text-xs font-medium select-none [@media(pointer:coarse)]:min-h-11 [@media(pointer:coarse)]:py-3.5">
        <span>Host-key trust (advanced)</span>
        <span className="text-foreground-alt/60 text-xs">optional</span>
      </summary>
      <p className="text-foreground-alt/70 mt-2 text-xs leading-relaxed">
        Trust mode:{' '}
        <span className="font-medium">{hostKeyTrustMode(config)}</span>. Leave
        the fields empty to ask on the first connection.
      </p>
      <div className="sm:grid-cols-form mt-3 grid gap-2">
        <WizardField
          label="Algorithm"
          value={config.hostKeyAlgorithm ?? 'ssh-ed25519'}
          onChange={(e) => onConfigChange({ hostKeyAlgorithm: e.target.value })}
          placeholder="ssh-ed25519"
          mono
        />
        <WizardField
          label="Fingerprint"
          value={config.hostKeyFingerprint ?? ''}
          onChange={(e) =>
            onConfigChange({ hostKeyFingerprint: e.target.value })
          }
          placeholder="SHA256:..."
          mono
        />
      </div>
      <WizardTextareaField
        label="Public key"
        value={config.hostKeyPublicKey ?? ''}
        onChange={(e) => onConfigChange({ hostKeyPublicKey: e.target.value })}
        placeholder="[host]:22 ssh-ed25519 AAAA… or ssh-ed25519 AAAA…"
        className="min-h-16 font-mono text-xs"
        fieldClassName="mt-2"
      />
    </details>
  )
}

/**
 * SshSetupModeCard shows the setup actions. Installing the agent is
 * unavailable.
 */
function SshSetupModeCard({
  setupMode,
  onConfigChange,
}: {
  setupMode: SshSetupMode
  onConfigChange: (patch: Partial<SshHostWizardConfig>) => void
}) {
  return (
    <div className={sshCardClassName}>
      <div className="text-foreground mb-2 text-xs font-medium">
        What do you want to do?
      </div>
      <div className="grid grid-cols-1 gap-2 sm:grid-cols-2">
        <AuthModeButton
          active={setupMode === 'host'}
          label="Add SSH Host"
          onClick={() => onConfigChange({ setupMode: 'host' })}
        />
        <AuthModeButton
          active={setupMode === 'install-agent'}
          label="Install Agent"
          onClick={() => undefined}
          disabled
        />
      </div>
    </div>
  )
}

/** SshReviewCard summarizes the SSH host before it is created. */
function SshReviewCard({
  config,
  authMode,
}: {
  config: SshHostWizardConfig
  authMode: SshAuthMode
}) {
  const host = config.host?.trim()
  const endpoint = host
    ? `${host}:${normalizeSshPort(config.port)}`
    : 'Host not set'

  return (
    <div className={sshCardClassName}>
      <div className="text-foreground mb-2 text-xs font-medium">Review</div>
      <dl className="grid gap-2 text-xs sm:grid-cols-2">
        <ReviewRow label="Host label" value={host || 'Not set'} />
        <ReviewRow label="SSH endpoint" value={endpoint} mono />
        <ReviewRow
          label="Username"
          value={config.username?.trim() || 'Not set'}
        />
        <ReviewRow
          label="Credential"
          value={authMode === 'private-key' ? 'Private key' : 'Password'}
        />
        <ReviewRow label="Trust mode" value={hostKeyTrustMode(config)} />
      </dl>
    </div>
  )
}

function ReviewRow({
  label,
  value,
  mono = false,
}: {
  label: string
  value: string
  mono?: boolean
}) {
  return (
    <div className="min-w-0">
      <dt className="text-foreground-alt/60">{label}</dt>
      <dd
        className={cn(
          'text-foreground mt-0.5 truncate',
          mono && 'font-mono text-xs',
        )}
      >
        {value}
      </dd>
    </div>
  )
}

function AuthModeButton({
  active,
  label,
  onClick,
  disabled = false,
}: {
  active: boolean
  label: string
  onClick: () => void
  disabled?: boolean
}) {
  return (
    <button
      type="button"
      aria-pressed={active}
      disabled={disabled}
      onClick={onClick}
      className={cn(
        'h-8 rounded-md border px-3 text-xs font-medium transition-all duration-150',
        disabled && 'cursor-not-allowed opacity-50',
        active
          ? 'border-brand/30 bg-brand/10 text-foreground'
          : 'border-foreground/10 bg-background/20 text-foreground-alt hover:border-foreground/20 hover:bg-foreground/5',
      )}
    >
      {label}
    </button>
  )
}

function CommandPanel({
  title,
  command,
  icon,
}: {
  title: string
  command: string
  icon: ReactNode
}) {
  return (
    <div className="border-foreground/6 bg-background-card/30 rounded-lg border p-3.5">
      <div className="mb-2 flex items-center justify-between gap-2">
        <div className="text-foreground flex min-w-0 items-center gap-2 text-xs font-medium">
          {icon}
          <span>{title}</span>
        </div>
        <CopyButton text={command} label={`Copy ${title}`} />
      </div>
      <pre className="border-foreground/8 bg-background/40 text-foreground-alt micro-seven overflow-x-auto rounded-md border p-2 font-mono leading-relaxed">
        {command}
      </pre>
    </div>
  )
}

function SpaceLinkApprovalPanel({
  config,
  ticket,
  setupCommand,
  installSetupCommand,
  sharedObjectId,
  busy,
  error,
  supported,
  loading,
  onTicketChange,
  onApprove,
  onSignIn,
}: {
  config: AddDeviceWizardConfig
  ticket: string
  setupCommand: string
  installSetupCommand: string
  sharedObjectId?: string
  busy: boolean
  error?: string
  supported: boolean
  loading: boolean
  onTicketChange: (value: string) => void
  onApprove: () => void
  onSignIn: () => void
}) {
  const ticketId = useId()
  if (loading) {
    return (
      <LoadingCard
        view={{
          state: 'active',
          title: 'Checking device linking',
          detail: 'Checking whether this session can approve device links.',
        }}
      />
    )
  }

  if (!supported) {
    return (
      <div className="border-foreground/6 bg-background-card/30 rounded-lg border p-3.5">
        <div className="text-foreground text-xs font-medium">
          Spacewave Cloud required
        </div>
        <p className="text-foreground-alt/60 mt-1 text-xs">
          {DEVICE_APPROVAL_CLOUD_REQUIRED}
        </p>
        <Button
          variant="brandOutline"
          size="toolbarWide"
          onClick={onSignIn}
          className="mt-3"
        >
          <LuLogIn className="size-3.5" />
          Sign in or create account
        </Button>
      </div>
    )
  }

  const ticketReady = ticket.trim().length > 0

  return (
    <div className="space-y-3">
      {!ticketReady && (
        <div>
          <h3 className="text-foreground text-xs font-medium">
            1. Run setup on the Device
          </h3>
          <p className="text-foreground-alt/70 mt-1 text-xs leading-relaxed">
            Choose the command that matches the Device. Both print a ticket.
          </p>
          <div className="mt-2 space-y-2">
            <CommandPanel
              title="Spacewave already installed"
              command={setupCommand}
              icon={<LuTerminal className="size-3.5" />}
            />
            <CommandPanel
              title="Install and run"
              command={installSetupCommand}
              icon={<LuTerminal className="size-3.5" />}
            />
            {sharedObjectId && (
              <CommandPanel
                title="Attach an already-enrolled Device to this Space"
                command={`spacewave device policy space add --space ${sharedObjectId}`}
                icon={<LuTerminal className="size-3.5" />}
              />
            )}
          </div>
        </div>
      )}
      <div className="border-foreground/6 bg-background-card/30 rounded-lg border p-3.5">
        <label
          htmlFor={ticketId}
          className="text-foreground text-xs font-medium select-none"
        >
          {ticketReady ? 'Approve Device ticket' : '2. Paste the Device ticket'}
        </label>
        <p className="text-foreground-alt/70 mt-1 text-xs leading-relaxed">
          {ticketReady
            ? 'The ticket is ready. Approve it to create the completion command.'
            : 'Paste the base64 ticket printed by the Device setup command.'}
        </p>
        <textarea
          id={ticketId}
          aria-label="Device ticket"
          value={ticket}
          onChange={(e) => onTicketChange(e.target.value)}
          placeholder="Paste the base64 ticket from spacewave device setup"
          disabled={busy}
          className="border-foreground/10 bg-background/20 text-foreground placeholder:text-foreground-alt/40 focus-visible:border-brand/50 focus-visible:ring-brand/15 mt-2 min-h-24 w-full rounded-md border p-2 font-mono text-xs outline-none disabled:opacity-60"
        />
        {config.preview && (
          <div className="text-foreground-alt/60 mt-2 grid gap-1 text-xs">
            <span>{config.preview.label || 'Device'}</span>
            {config.preview.agentPeerId && (
              <span className="truncate font-mono">
                {config.preview.agentPeerId}
              </span>
            )}
          </div>
        )}
        {busy && (
          <p className="text-foreground-alt/80 mt-2 text-xs leading-relaxed">
            Checking ticket and preparing enrollment…
          </p>
        )}
        {error && (
          <div
            className="border-destructive/15 bg-destructive/5 text-destructive mt-2 rounded-md border p-2 text-xs leading-relaxed"
            role="alert"
          >
            <div className="font-medium">Ticket could not be approved</div>
            <div className="mt-0.5">{error}</div>
          </div>
        )}
        {ticketReady && (
          <Button
            onClick={onApprove}
            disabled={busy}
            variant="brandOutline"
            size="toolbarWide"
            className="mt-3"
          >
            <LuClipboardCheck className="size-3.5" />
            {busy ? 'Checking ticket…' : 'Approve'}
          </Button>
        )}
      </div>
    </div>
  )
}

async function approveTicket({
  ws,
  sharedObjectId,
  ticket,
  config,
  session,
  providerId,
  setBusy,
  setError,
  persist,
  nextStep = 2,
}: {
  ws: UseWizardStateResult
  sharedObjectId: string
  ticket: string
  config: AddDeviceWizardConfig
  session: Session | undefined
  providerId?: string
  setBusy: (busy: boolean) => void
  setError?: (message: string) => void
  persist: (config: AddDeviceWizardConfig, step?: number) => Promise<void>
  nextStep?: number
}) {
  if (!sharedObjectId) {
    toast.error('Open this wizard from a mounted Space before approval')
    return
  }
  if (!session) {
    toast.error('Spacewave session is not ready')
    return
  }
  setBusy(true)
  try {
    await ws.persistDraftState()
    const ticketBytes = base64ToBytes(ticket)
    const isLocal = providerId === 'local'
    const preview = isLocal
      ? await session.localProvider.previewSpaceLink({ ticket: ticketBytes })
      : await session.spacewave.previewSpaceLink({ ticket: ticketBytes })
    if (
      preview.completionMode !==
      SpaceLinkCompletionMode.SpaceLinkCompletionMode_CLI
    ) {
      throw new Error('Device setup requires CLI SpaceLink completion')
    }
    let completionText = ''
    let deviceKey = ''
    if (isLocal) {
      const approval = await session.localProvider.approveSpaceLink({
        ticket: ticketBytes,
        resourceId: sharedObjectId,
      })
      if (!approval.completion) {
        throw new Error('SpaceLink approval did not return completion data')
      }
      if (!approval.deviceObjectKey) {
        throw new Error(DEVICE_KEY_MISSING)
      }
      completionText =
        DEVICE_LOCAL_COMPLETION_PREFIX +
        bytesToBase64(LocalSpaceLinkCompletion.toBinary(approval.completion))
      deviceKey = approval.deviceObjectKey
    } else {
      const approval = await session.spacewave.approveSpaceLink({
        ticket: ticketBytes,
        resourceId: new TextEncoder().encode(sharedObjectId),
      })
      if (!approval.completion) {
        throw new Error('SpaceLink approval did not return completion data')
      }
      if (!approval.deviceObjectKey) {
        throw new Error(DEVICE_KEY_MISSING)
      }
      if (
        approval.completionMode !==
        SpaceLinkCompletionMode.SpaceLinkCompletionMode_CLI
      ) {
        throw new Error('Device setup requires CLI SpaceLink completion')
      }
      completionText = bytesToBase64(
        SpaceLinkCallback.toBinary(approval.completion),
      )
      deviceKey = approval.deviceObjectKey
    }
    await persist(
      {
        ...config,
        ticket,
        completion: completionText,
        deviceKey,
        preview: {
          label: preview.label,
          agentPeerId: bytesToDisplay(preview.agentPeerId),
          targetHint: decodeUTF8(preview.targetHint),
          expiresAt: preview.expiresAt?.toString(),
        },
      },
      nextStep,
    )
    toast.success('Device approved')
  } catch (err) {
    const message = getApprovalErrorMessage(err)
    setError?.(message)
    toast.error(
      message === DEVICE_APPROVAL_CLOUD_REQUIRED
        ? message
        : `Ticket could not be approved. ${message}`,
    )
  } finally {
    setBusy(false)
  }
}

export function getApprovalErrorMessage(error: unknown): string {
  if (isUnimplementedRpcError(error)) {
    return DEVICE_APPROVAL_CLOUD_REQUIRED
  }
  if (error instanceof Error && error.message === DEVICE_KEY_MISSING) {
    return DEVICE_KEY_MISSING
  }
  return 'Check the ticket and try again.'
}

function isUnimplementedRpcError(error: unknown): boolean {
  const message =
    error instanceof Error
      ? error.message
      : typeof error === 'string'
        ? error
        : ''
  if (/\bunimplemented\b|\bmethod not implemented\b/i.test(message)) {
    return true
  }
  if (typeof error !== 'object' || error === null || !('rpcError' in error)) {
    return false
  }
  return (
    typeof error.rpcError === 'string' &&
    /\bunimplemented\b|\bmethod not implemented\b/i.test(error.rpcError)
  )
}

// createSshCredentialSecrets stores the credentials the person entered as
// Secrets under the derived keys and returns their references.
async function createSshCredentialSecrets({
  space,
  label,
  config,
  draft,
  world,
  readerPublicKeyPem,
  keys,
}: {
  space: Space
  label: string
  config: SshHostWizardConfig
  draft: SshCredentialDraft
  world: IWorldState
  readerPublicKeyPem: string
  keys: SshHostKeys
}): Promise<SshHostCredentialRefs> {
  const put = async (
    objectKey: string,
    suffix: string,
    kind: string,
    contentType: string,
    value: string,
  ) => {
    await putKeyedSecret(space, world, {
      objectKey,
      displayName: `${label} SSH ${suffix}`,
      kind,
      contentType,
      value: new TextEncoder().encode(value),
      readerPublicKeyPem: new TextEncoder().encode(readerPublicKeyPem),
    })
    return objectKey
  }
  if ((config.authMode ?? 'password') !== 'private-key') {
    return {
      passwordSecretObjectKey: await put(
        keys.password,
        'password',
        SecretKindSSHPassword,
        SSHTextCredentialContentType,
        draft.password,
      ),
    }
  }
  const hasPassphrase = !!draft.passphrase.trim()
  const [privateKeySecretObjectKey, passphraseSecretObjectKey] =
    await Promise.all([
      put(
        keys.privateKey,
        'private key',
        SecretKindSSHPrivateKey,
        SSHPrivateKeyContentType,
        draft.privateKey,
      ),
      hasPassphrase
        ? put(
            keys.passphrase,
            'passphrase',
            SecretKindSSHPassphrase,
            SSHTextCredentialContentType,
            draft.passphrase,
          )
        : Promise.resolve(undefined),
    ])
  const credentials: SshHostCredentialRefs = {
    privateKeySecretObjectKey,
  }
  if (passphraseSecretObjectKey) {
    credentials.passphraseSecretObjectKey = passphraseSecretObjectKey
  }
  return credentials
}

function buildSshHostKeyPins(
  config: SshHostWizardConfig,
  acceptedByPeerId: string,
  acceptedAt: Date,
): SshHostKeyPin[] {
  const publicKey = normalizeSshHostPublicKey(config.hostKeyPublicKey)
  const fingerprint = config.hostKeyFingerprint?.trim()
  if (!publicKey && !fingerprint) return []
  const publicKeyAlgorithm = getSshPublicKeyAlgorithm(publicKey)
  return [
    {
      algorithm:
        publicKeyAlgorithm || (config.hostKeyAlgorithm ?? 'ssh-ed25519').trim(),
      publicKey,
      sha256Fingerprint: fingerprint,
      acceptedByPeerId,
      acceptedAt,
    },
  ]
}

function getSshCreateError(
  config: SshHostWizardConfig,
  draft: SshCredentialDraft,
): string {
  if (!config.host?.trim()) return 'SSH host is required'
  if (!config.username?.trim()) return 'SSH username is required'
  const port = normalizeSshPort(config.port)
  if (port < 1 || port > 65535) return 'SSH port is invalid'
  const authMode = config.authMode ?? 'password'
  if (authMode === 'private-key' && !draft.privateKey.trim()) {
    return 'SSH private key is required'
  }
  const publicKey = normalizeSshHostPublicKey(config.hostKeyPublicKey)
  const hasManualTrust = !!publicKey || !!config.hostKeyFingerprint?.trim()
  const publicKeyAlgorithm = getSshPublicKeyAlgorithm(publicKey)
  if (
    hasManualTrust &&
    !publicKeyAlgorithm &&
    !(config.hostKeyAlgorithm ?? 'ssh-ed25519').trim()
  ) {
    return 'SSH host key algorithm is required'
  }
  return ''
}

function normalizeSshHostPublicKey(value: string | undefined): string {
  const raw = value?.trim()
  if (!raw) return ''
  const fields = raw.split(/\s+/)
  const keyIndex = fields.findIndex(isSshPublicKeyAlgorithm)
  if (keyIndex >= 0 && fields[keyIndex + 1]) {
    return `${fields[keyIndex]} ${fields[keyIndex + 1]}`
  }
  return raw
}

function getSshPublicKeyAlgorithm(publicKey: string): string {
  const fields = publicKey.trim().split(/\s+/)
  return isSshPublicKeyAlgorithm(fields[0] ?? '') ? fields[0] : ''
}

function isSshPublicKeyAlgorithm(value: string): boolean {
  return (
    value.startsWith('ssh-') ||
    value.startsWith('ecdsa-') ||
    value.startsWith('sk-ssh-') ||
    value.startsWith('sk-ecdsa-')
  )
}

// sshEndpoint is the endpoint an SSH Host is created with from the form.
function sshEndpoint(config: SshHostWizardConfig): SshHostEndpoint {
  return {
    host: config.host?.trim(),
    port: normalizeSshPort(config.port),
    username: config.username?.trim(),
  }
}

function normalizeSshPort(port: number | undefined): number {
  if (!Number.isFinite(port) || !port) return DEFAULT_SSH_PORT
  return Math.trunc(port)
}

function parsePortInput(value: string): number | undefined {
  const parsed = Number.parseInt(value, 10)
  if (!Number.isFinite(parsed)) return undefined
  return parsed
}

// deleteUnnamedSshSecrets deletes each credential Secret a Finish press
// recorded on the wizard that no SSH Host the wizard made references. Deleting
// a recorded key whose Secret was never created does nothing.
async function deleteUnnamedSshSecrets(
  space: Space | null | undefined,
  { objectKey, spaceWorld, configData }: WizardCancelContext,
) {
  const recorded = decodeConfig(configData).secretObjectKeys ?? []
  if (!recorded.length) return
  if (!space) throw new Error('Space resource is not ready')
  const named = new Set(
    (await readSshHostsMade(spaceWorld, objectKey)).flatMap(({ host }) => {
      const c = host.credentials
      return [
        c?.passwordSecretObjectKey,
        c?.privateKeySecretObjectKey,
        c?.passphraseSecretObjectKey,
      ]
    }),
  )
  await Promise.all(
    recorded
      .filter((key) => !named.has(key))
      .map((key) => space.deleteSecret({ objectKey: key })),
  )
}

function decodeConfig(data: Uint8Array | undefined): AddDeviceWizardConfig {
  if (!data?.length) return {}
  try {
    return JSON.parse(new TextDecoder().decode(data)) as AddDeviceWizardConfig
  } catch {
    return {}
  }
}

function encodeConfig(config: AddDeviceWizardConfig): Uint8Array {
  return new TextEncoder().encode(JSON.stringify(config))
}

function buildSetupCommand(label: string, sharedObjectId: string): string {
  return ['spacewave', buildDeviceSetupArgs(label, sharedObjectId)].join(' ')
}

function buildInstallSetupCommand(
  label: string,
  sharedObjectId: string,
): string {
  return [
    `tmp=$(mktemp) || exit; trap 'rm -f "$tmp"' 0 HUP INT TERM; curl -fsSL --output "$tmp" https://raw.githubusercontent.com/s4wave/spacewave/master/scripts/spacewave.sh || exit; sh "$tmp"`,
    buildDeviceSetupArgs(label, sharedObjectId),
  ].join(' ')
}

function buildDeviceSetupArgs(label: string, sharedObjectId: string): string {
  const parts = ['device', 'setup', '--label', quoteShellArg(label)]
  if (sharedObjectId) {
    parts.push('--target-hint', quoteShellArg(sharedObjectId))
  }
  return parts.join(' ')
}

function quoteShellArg(value: string): string {
  if (/^[a-zA-Z0-9_./:@%+=,-]+$/.test(value)) return value
  return `'${value.replaceAll("'", "'\"'\"'")}'`
}

function base64ToBytes(value: string): Uint8Array {
  const clean = value.trim()
  const binary = atob(clean)
  return Uint8Array.from(binary, (char) => char.charCodeAt(0))
}

function bytesToBase64(bytes: Uint8Array): string {
  return btoa(Array.from(bytes, (byte) => String.fromCharCode(byte)).join(''))
}

function bytesToDisplay(bytes: Uint8Array | undefined): string {
  if (!bytes?.length) return ''
  return bytesToBase64(bytes)
}

function decodeUTF8(bytes: Uint8Array | undefined): string {
  if (!bytes?.length) return ''
  return new TextDecoder().decode(bytes)
}
