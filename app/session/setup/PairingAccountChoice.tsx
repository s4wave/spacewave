import { useState } from 'react'
import { LuUsers } from 'react-icons/lu'

import {
  AccountOutcome,
  type AccountChoice,
  type AccountOffer,
} from '@s4wave/core/pairing/pairing.pb.js'
import { cn } from '@s4wave/web/style/utils.js'

import {
  SetupStep,
  SetupStepActions,
  SetupStepButton,
  SetupStepError,
  SetupStepHeader,
  SetupStepWaiting,
} from './SetupStep.js'

interface PairingAccountChoiceProps {
  choice: AccountChoice
  receiving: boolean
  onChoose: (outcome: AccountOutcome) => Promise<void>
  onAbort: () => void
}

// accountLabel identifies the account using its name and provider type.
function accountLabel(account: AccountOffer | undefined): string {
  const provider =
    !account?.providerId || account.providerId === 'local' ? 'Local' : 'Cloud'
  return `${account?.displayName || 'Account'} (${provider})`
}

// PairingAccountChoice shows both accounts and lets the code-entering client
// propose the relationship that both clients must subsequently approve.
export function PairingAccountChoice({
  choice,
  receiving,
  onChoose,
  onAbort,
}: PairingAccountChoiceProps) {
  const [selected, setSelected] = useState(
    AccountOutcome.AccountOutcome_SIGN_IN_OFFERED,
  )
  const [submitting, setSubmitting] = useState(false)
  const [error, setError] = useState<string>()
  const offered = accountLabel(choice.offeredAccount)
  const current = accountLabel(choice.receivingAccount)
  const offeredMachine =
    choice.offeredAccount?.machineName || 'Device that shared the code'
  const receivingMachine =
    choice.receivingAccount?.machineName || 'Device entering the code'
  const inventory = (account: AccountOffer | undefined) => {
    const spaces = account?.spaceCount ?? 0
    const sessions = account?.sessionCount ?? 0
    return `${spaces} ${spaces === 1 ? 'Space' : 'Spaces'} and ${sessions} ${sessions === 1 ? 'Session' : 'Sessions'}`
  }
  const accounts = [
    {
      machine: offeredMachine,
      name: offered,
      holds: inventory(choice.offeredAccount),
    },
    {
      machine: receivingMachine,
      name: current,
      holds: inventory(choice.receivingAccount),
    },
  ]
  // The groups say what becomes of the other account, so each answer names
  // only the account it leads to and what changes.
  const groups = [
    {
      label: 'Keep both accounts',
      choices: [
        {
          outcome: AccountOutcome.AccountOutcome_SIGN_IN_OFFERED,
          label: `Sign in to ${offered}`,
          detail: `Adds it to ${receivingMachine}.`,
        },
        {
          outcome: AccountOutcome.AccountOutcome_SIGN_IN_RECEIVING,
          label: `Sign in to ${current}`,
          detail: `Adds it to ${offeredMachine}.`,
        },
      ],
    },
    {
      label: 'Merge into one, keeping its settings and storage',
      choices: [
        {
          outcome: AccountOutcome.AccountOutcome_MERGE_INTO_OFFERED,
          label: `Merge into ${offered}`,
          detail: `Moves ${inventory(choice.receivingAccount)}.`,
        },
        {
          outcome: AccountOutcome.AccountOutcome_MERGE_INTO_RECEIVING,
          label: `Merge into ${current}`,
          detail: `Moves ${inventory(choice.offeredAccount)}.`,
        },
      ],
    },
  ]

  const submit = async () => {
    setSubmitting(true)
    setError(undefined)
    try {
      await onChoose(selected)
    } catch (cause) {
      setError(
        cause instanceof Error ? cause.message : 'Account selection failed',
      )
      setSubmitting(false)
    }
  }

  return (
    <SetupStep>
      <SetupStepHeader icon={<LuUsers />} title="Choose an account">
        <p>
          These devices use different accounts. Nothing changes until both
          confirm.
        </p>
      </SetupStepHeader>
      <dl className="border-foreground/10 divide-foreground/6 grid grid-cols-2 divide-x rounded-lg border text-xs">
        {accounts.map(({ machine, name, holds }) => (
          <div key={machine} className="min-w-0 space-y-0.5 px-3.5 py-2.5">
            <dt className="text-foreground-alt break-words">{machine}</dt>
            <dd className="text-foreground text-sm font-medium break-words">
              {name}
            </dd>
            <dd className="text-foreground-alt tabular-nums">{holds}</dd>
          </div>
        ))}
      </dl>
      {receiving ? (
        <>
          <div className="space-y-4">
            {groups.map((group) => (
              <fieldset
                key={group.label}
                disabled={submitting}
                className="space-y-2"
              >
                <legend className="text-foreground text-xs font-medium">
                  {group.label}
                </legend>
                {group.choices.map(({ outcome, label, detail }) => (
                  <label
                    key={outcome}
                    className={cn(
                      'has-focus-visible:outline-brand flex cursor-pointer items-start gap-3 rounded-md border p-3 transition-colors has-focus-visible:outline-2 has-focus-visible:outline-offset-2',
                      selected === outcome
                        ? 'border-brand/30 bg-brand/5'
                        : 'border-foreground/10 bg-background/20 hover:border-foreground/20',
                    )}
                  >
                    <input
                      type="radio"
                      name="pairing-account-outcome"
                      checked={selected === outcome}
                      onChange={() => setSelected(outcome)}
                      className="accent-brand mt-0.5 size-4 shrink-0 outline-none"
                    />
                    <span className="min-w-0 space-y-0.5">
                      <span className="text-foreground block text-sm font-medium break-words">
                        {label}
                      </span>
                      <span className="text-foreground-alt block text-xs leading-normal break-words">
                        {detail}
                      </span>
                    </span>
                  </label>
                ))}
              </fieldset>
            ))}
          </div>
          {error && <SetupStepError>{error}</SetupStepError>}
        </>
      ) : (
        <SetupStepWaiting>
          Waiting for a choice on{' '}
          {choice.receivingAccount?.machineName || 'the other device'}…
        </SetupStepWaiting>
      )}
      <SetupStepActions>
        <SetupStepButton
          rank={receiving ? 'quiet' : 'secondary'}
          label="Cancel pairing"
          onClick={onAbort}
        />
        {receiving && (
          <SetupStepButton
            rank="primary"
            label="Review and verify"
            busy={submitting}
            disabled={submitting}
            onClick={() => void submit()}
          />
        )}
      </SetupStepActions>
    </SetupStep>
  )
}
