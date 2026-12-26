import type { ReactNode } from 'react'

import {
  AccountOutcome,
  type AccountChoice,
} from '@s4wave/core/pairing/pairing.pb.js'
import {
  NearbyTransportUnavailableReason,
  PairingStatus,
  type WatchPairingStatusResponse,
} from '@s4wave/sdk/session/session.pb.js'
import type { Session } from '@s4wave/sdk/session/session.js'
import { DirectAnswerFields } from '@s4wave/app/session/setup/DirectAnswerFields.js'
import { DirectOfferStep } from '@s4wave/app/session/setup/DirectOfferStep.js'
import { EnterCodeStep } from '@s4wave/app/session/setup/EnterCodeStep.js'
import { LinkDeviceChooseStep } from '@s4wave/app/session/setup/LinkDeviceChooseStep.js'
import { LinkDeviceDoneStep } from '@s4wave/app/session/setup/LinkDeviceDoneStep.js'
import { PairingAccountChoice } from '@s4wave/app/session/setup/PairingAccountChoice.js'
import { PairingStep } from '@s4wave/app/session/setup/PairingStep.js'
import { PairingVerificationStep } from '@s4wave/app/session/setup/PairingVerificationStep.js'
import { PairNearbyStep } from '@s4wave/app/session/setup/PairNearbyStep.js'
import {
  SetupStep,
  SetupStepCard,
} from '@s4wave/app/session/setup/SetupStep.js'

const noop = () => {}
const never = () => new Promise<never>(() => {})

const emoji = ['🐶', '🌲', '🍎', '🎸', '⭐', '🚀']
const offer = '3QJmnh8WvYb5tKcXr2LqZsNfGdPeAuT7RkVxHyMwCjB9oEi4'

// Demonstration accounts: one short name and one that must wrap.
const choice: AccountChoice = {
  outcome: AccountOutcome.AccountOutcome_SIGN_IN_OFFERED,
  offeredAccount: {
    displayName: 'Casey',
    providerId: 'local',
    machineName: 'Studio desktop',
    spaceCount: 12,
    sessionCount: 1,
  },
  receivingAccount: {
    displayName: 'casey-with-a-provider-username-that-runs-long',
    providerId: 'spacewave',
    machineName: 'Travel laptop',
    spaceCount: 1,
    sessionCount: 3,
  },
}

// fakeSession answers the calls a linking step makes with one held state.
function fakeSession(
  status: WatchPairingStatusResponse,
  overrides: Partial<Record<keyof Session, unknown>> = {},
): Session {
  return {
    generatePairingCode: () => Promise.resolve('ABCD1234'),
    createLocalPairingOffer: () => Promise.resolve({ offerPayload: offer }),
    async *watchPairingStatus() {
      yield status
      await never()
    },
    confirmPairing: () =>
      Promise.resolve({ sessionListEntry: { sessionIndex: 1 } }),
    ...overrides,
  } as unknown as Session
}

const waiting = fakeSession({
  status: PairingStatus.PairingStatus_WAITING_FOR_PEER,
})

// verifying is a pairing whose emoji both people compare.
const verifying: WatchPairingStatusResponse = {
  status: PairingStatus.PairingStatus_VERIFYING_EMOJI,
  accountId: 'demo',
  accountName: 'Casey',
  remoteLabel: 'Travel laptop',
  emoji,
}

const chooseProps = {
  onDownload: noop,
  onGenerate: noop,
  onPairNearby: noop,
  onEnterCode: noop,
  onDirectOffer: noop,
  onDirectAnswer: noop,
  onSkip: noop,
}

const verify = (session: Session) => (
  <PairingVerificationStep session={session} onContinue={noop} onAbort={noop} />
)

const nearby = (
  session: Session | null,
  capability: Parameters<typeof PairNearbyStep>[0]['capability'],
) => (
  <PairNearbyStep
    session={session}
    capability={capability}
    onPaired={noop}
    onBack={noop}
  />
)

const done = (session: Session) => (
  <LinkDeviceDoneStep
    session={session}
    remotePeerId="demo"
    onDone={noop}
    onLinkMore={noop}
  />
)

const answer = (payload: string | null) => (
  <SetupStep>
    <DirectAnswerFields
      offerInput=""
      onOfferInput={noop}
      answerPayload={payload}
      onScan={noop}
    />
  </SetupStep>
)

// fixtures lists the linking screens in the order a person meets them. bare
// states stand on the page; the rest sit in the step's card.
const fixtures: { label: string; bare?: boolean; view: ReactNode }[] = [
  {
    label: 'Choose: nearby available',
    bare: true,
    view: (
      <LinkDeviceChooseStep
        {...chooseProps}
        nearbyTransport={{ available: true }}
      />
    ),
  },
  {
    label: 'Choose: nearby unavailable',
    bare: true,
    view: (
      <LinkDeviceChooseStep
        {...chooseProps}
        nearbyTransport={{
          available: false,
          unavailableReason: NearbyTransportUnavailableReason.UNSUPPORTED_MACOS,
        }}
      />
    ),
  },
  {
    label: 'Code: waiting for the other device',
    view: (
      <PairingStep
        session={waiting}
        onRemotePeerResolved={noop}
        onBack={noop}
      />
    ),
  },
  {
    label: 'Code: service unreachable',
    view: (
      <PairingStep
        session={fakeSession(
          { status: PairingStatus.PairingStatus_IDLE },
          {
            generatePairingCode: () =>
              Promise.reject(new Error('Failed to fetch')),
          },
        )}
        onRemotePeerResolved={noop}
        onBack={noop}
      />
    ),
  },
  {
    label: 'Enter a code',
    view: (
      <EnterCodeStep
        session={waiting}
        onRemotePeerResolved={noop}
        onBack={noop}
      />
    ),
  },
  {
    label: 'Direct: show the offer',
    view: (
      <DirectOfferStep
        session={waiting}
        onRemotePeerResolved={noop}
        onBack={noop}
      />
    ),
  },
  { label: 'Direct: take the offer', view: answer(null) },
  { label: 'Direct: carry the response back', view: answer(offer) },
  { label: 'Connecting', view: verify(waiting) },
  {
    label: 'Accounts: this device chooses',
    view: (
      <PairingAccountChoice
        choice={choice}
        receiving
        onChoose={never}
        onAbort={noop}
      />
    ),
  },
  {
    label: 'Accounts: the other device chooses',
    view: (
      <PairingAccountChoice
        choice={choice}
        receiving={false}
        onChoose={never}
        onAbort={noop}
      />
    ),
  },
  { label: 'Compare emoji', view: verify(fakeSession(verifying)) },
  {
    label: 'Waiting for the other device to confirm',
    view: verify(
      fakeSession({
        ...verifying,
        status: PairingStatus.PairingStatus_WAITING_FOR_REMOTE_CONFIRM,
      }),
    ),
  },
  {
    label: 'Pairing failed',
    view: verify(
      fakeSession({
        status: PairingStatus.PairingStatus_FAILED,
        errorMessage: 'The other device did not connect in time.',
      }),
    ),
  },
  {
    label: 'Opening the account',
    view: done(fakeSession({}, { confirmPairing: never })),
  },
  { label: 'Connected', view: done(waiting) },
  { label: 'Nearby: checking', view: nearby(null, undefined) },
  {
    label: 'Nearby: ready',
    view: nearby(fakeSession({ status: PairingStatus.PairingStatus_IDLE }), {
      available: true,
    }),
  },
  {
    label: 'Nearby: unavailable',
    view: nearby(null, {
      available: false,
      unavailableReason: NearbyTransportUnavailableReason.UNSUPPORTED_MACOS,
    }),
  },
]

// LinkDeviceDebug renders the device linking screens in each state as one
// contact sheet, with demonstration accounts and codes.
export function LinkDeviceDebug() {
  return (
    <main className="bg-background-landing text-foreground h-full w-full overflow-auto px-4 py-8 sm:px-6">
      <h1 className="mb-1 text-sm font-medium">Link a device</h1>
      <p className="text-foreground-alt mb-6 text-xs">
        Demonstration accounts and codes.
      </p>
      <div className="flex flex-wrap items-start gap-6">
        {fixtures.map(({ label, bare, view }) => (
          <section
            key={label}
            aria-label={label}
            className="w-full max-w-md min-w-0"
          >
            <p className="text-foreground-alt mb-2 text-xs">{label}</p>
            {bare ? view : <SetupStepCard>{view}</SetupStepCard>}
          </section>
        ))}
      </div>
    </main>
  )
}
