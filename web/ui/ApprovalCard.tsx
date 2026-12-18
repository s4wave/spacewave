// Adapted from Beautiful UI's ApprovalCard
// (https://www.beautifului.dev/#approval-card).
// Copyright (c) 2026 Shane Levine. Licensed under the MIT License; the full
// license text is in ATTRIBUTION.md.
// SPDX-License-Identifier: MIT
import {
  useEffect,
  useReducer,
  useRef,
  useState,
  type KeyboardEvent,
  type ReactNode,
} from 'react'
import { LuCheck, LuChevronDown, LuChevronUp } from 'react-icons/lu'

import { cn } from '@s4wave/web/style/utils.js'

import { Press } from '@s4wave/web/ui/Press.js'
import { Shimmer } from '@s4wave/web/ui/Shimmer.js'

import {
  emptyApproval,
  reduceApproval,
  draftOf,
  answerOf,
} from './approval-card.js'
import type {
  ApprovalPhase,
  ApprovalAsk,
  ApprovalAnswer,
  ApprovalDraft,
} from './approval-card.js'

export type {
  ApprovalPhase,
  ApprovalAsk,
  ApprovalAnswer,
  ApprovalDraft,
  ApprovalState,
  ApprovalAction,
} from './approval-card.js'

// hints says what an ask that takes no answer shows in the footer.
const hints: Partial<Record<ApprovalPhase, string>> = {
  confirmed: 'Answered',
  closed: 'Closed',
  expired: 'Expired',
}

/**
 * ApprovalCard answers asks one at a time, a counter rolling between them
 * when there are several. A radio ask sends the option picked; a check ask
 * and the own-words line send with Send or Enter. The owner reports each
 * ask's phase and the card never moves it: a refused answer keeps its
 * draft and offers Try again, and an ask that takes no answer says why.
 *
 * hold names why no answer can be sent now, such as Offline; it holds every
 * answer control and shows in the footer.
 */
export function ApprovalCard({
  asks,
  hold,
  label,
  onAnswer,
  onRetry,
}: {
  asks: readonly ApprovalAsk[]
  hold?: string
  /** label names the card for a screen reader when no ask has a title. */
  label?: string
  onAnswer: (key: string, answer: ApprovalAnswer) => void
  onRetry?: (key: string) => void
}) {
  // Show the ask the card is on, held to the asks the owner still passes.
  const [state, dispatch] = useReducer(reduceApproval, emptyApproval)
  const at = Math.min(state.at, Math.max(asks.length - 1, 0))
  const ask = asks.at(at)
  if (!ask) return null

  // Derive the presses from the ask on screen, as ApprovalCard.tla's Shown.
  const answerable = (ask.phase === 'open' || ask.phase === 'failed') && !hold
  const draft = draftOf(state, ask)
  const answer = answerOf(draft)
  const canSend = answerable && !!answer
  const send = () => {
    if (answer) onAnswer(ask.key, answer)
  }

  // pick answers a radio ask at once, and checks an option on a check ask.
  const pick = (option: string) => {
    dispatch({ type: 'pick', key: ask.key, kind: ask.kind, option })
    if (ask.kind === 'radio') onAnswer(ask.key, { options: [option], text: '' })
  }

  return (
    <div
      role="group"
      aria-label={ask.title ?? label}
      data-phase={ask.phase}
      className="bg-popover border-popover-border text-popover-foreground flex min-w-0 flex-col rounded-lg border"
    >
      <AskBody
        key={ask.key}
        ask={ask}
        draft={draft}
        answerable={answerable}
        onPick={pick}
        onText={(text) =>
          dispatch({ type: 'text', key: ask.key, kind: ask.kind, text })
        }
        onEnter={canSend ? send : undefined}
      />
      <Bar
        ask={ask}
        at={at}
        count={asks.length}
        hold={hold}
        canSend={canSend}
        onGo={(n) => dispatch({ type: 'go', at: n })}
        onSend={send}
        onRetry={onRetry}
      />
    </div>
  )
}

// Bar is the card's foot: the counter between asks, where the ask stands,
// and Send for an ask that sends with a press. It shows only when one of
// them has something to say.
function Bar({
  ask,
  at,
  count,
  hold,
  canSend,
  onGo,
  onSend,
  onRetry,
}: {
  ask: ApprovalAsk
  at: number
  count: number
  hold?: string
  canSend: boolean
  onGo: (at: number) => void
  onSend: () => void
  onRetry?: (key: string) => void
}) {
  const sends =
    (ask.kind === 'check' || ask.words !== undefined) &&
    (ask.phase === 'open' || ask.phase === 'failed')
  if (count < 2 && ask.phase === 'open' && !hold && !sends) return null
  return (
    <div className="border-foreground/8 flex min-h-10 min-w-0 items-center gap-2 border-t px-3 py-1.5">
      {count > 1 ? <Counter at={at} count={count} onGo={onGo} /> : null}
      <Footer
        ask={ask}
        hold={hold}
        retry={
          ask.phase === 'failed' && !hold && onRetry
            ? () => onRetry(ask.key)
            : undefined
        }
      />
      {sends ? (
        <Press
          label="Send"
          showLabel="always"
          primary
          className="ml-auto"
          disabled={!canSend}
          onClick={onSend}
        />
      ) : null}
    </div>
  )
}

// AskBody is the ask on screen: its title, its options and the own-words
// line. onEnter sends the words on Enter while an answer can send.
function AskBody({
  ask,
  draft,
  answerable,
  onPick,
  onText,
  onEnter,
}: {
  ask: ApprovalAsk
  draft: ApprovalDraft
  answerable: boolean
  onPick: (option: string) => void
  onText: (text: string) => void
  onEnter?: () => void
}) {
  const picked = new Set(draft.picked)
  const onWordsKey = (e: KeyboardEvent<HTMLInputElement>) => {
    // A key that confirms an IME candidate belongs to the composition.
    if (e.nativeEvent.isComposing || e.key !== 'Enter' || !onEnter) return
    e.preventDefault()
    onEnter()
  }
  return (
    <div
      aria-live="polite"
      className="motion-safe:animate-in fade-in-0 flex min-w-0 flex-col gap-2 px-3 pt-3 pb-2"
    >
      {ask.title ? (
        <p className="text-foreground m-0 text-sm font-medium break-words">
          {ask.title}
        </p>
      ) : null}
      {ask.options.length ? (
        <ul
          aria-label="Options"
          className="m-0 -mx-1 flex list-none flex-col gap-0.5 p-0"
        >
          {ask.options.map((option) => (
            <li key={option}>
              <OptionRow
                option={option}
                kind={ask.kind}
                on={picked.has(option)}
                busy={ask.phase === 'sending' && picked.has(option)}
                disabled={!answerable}
                mark={ask.mark?.(option)}
                onPick={() => onPick(option)}
              />
            </li>
          ))}
        </ul>
      ) : null}
      {ask.words !== undefined ? (
        <input
          value={draft.text}
          disabled={!answerable}
          placeholder={ask.words}
          aria-label={ask.words || 'Your answer'}
          onChange={(e) => onText(e.target.value)}
          onKeyDown={onWordsKey}
          className="border-foreground/12 bg-background-primary text-foreground placeholder:text-foreground-alt/50 focus-visible:outline-brand min-h-9 w-full min-w-0 rounded-md border px-2 text-sm focus-visible:outline-2 disabled:opacity-60"
        />
      ) : null}
    </div>
  )
}

// OptionRow is one option: a round mark for a pick, a square for a check,
// then its text and any tag.
function OptionRow({
  option,
  kind,
  on,
  busy,
  disabled,
  mark,
  onPick,
}: {
  option: string
  kind: 'radio' | 'check'
  on: boolean
  busy: boolean
  disabled: boolean
  mark?: ReactNode
  onPick: () => void
}) {
  return (
    <button
      type="button"
      aria-pressed={on}
      aria-busy={busy || undefined}
      disabled={disabled}
      onClick={onPick}
      className="hover:bg-foreground/5 focus-visible:outline-brand flex min-h-9 w-full cursor-pointer items-center gap-2 rounded-md p-1 text-left text-sm transition-colors focus-visible:outline-2 disabled:cursor-default disabled:opacity-60 disabled:hover:bg-transparent"
    >
      <span
        aria-hidden
        className={cn(
          'grid size-4 shrink-0 place-items-center transition-colors duration-200',
          kind === 'radio' ? 'rounded-full' : 'rounded-[4px]',
          on
            ? 'bg-foreground text-background-primary'
            : 'text-transparent shadow-[inset_0_0_0_1.5px_var(--color-foreground-alt)]',
        )}
      >
        {kind === 'radio' ? (
          <span
            className={cn(
              'bg-background-primary size-1.5 rounded-full transition-transform duration-200',
              on ? 'scale-100' : 'scale-0',
            )}
          />
        ) : (
          <LuCheck className="size-3" strokeWidth={3} />
        )}
      </span>
      <span
        className={cn(
          'min-w-0 flex-1 break-words',
          on ? 'text-foreground' : 'text-foreground-alt',
        )}
      >
        {option}
      </span>
      {busy ? <Shimmer active>Sending…</Shimmer> : mark}
    </button>
  )
}

// Footer says where the ask on screen stands: sending, not sent with its
// reason and Try again, answered, closed, expired, or held.
function Footer({
  ask,
  hold,
  retry,
}: {
  ask: ApprovalAsk
  hold?: string
  retry?: () => void
}) {
  // A sending answer shimmers until its owner settles it.
  if (ask.phase === 'sending') {
    return (
      <span className="text-foreground-alt/72 min-w-0 truncate text-xs">
        <Shimmer active>Sending…</Shimmer>
      </span>
    )
  }
  if (ask.phase === 'failed') {
    return (
      <span
        role="alert"
        className="text-error flex min-w-0 items-center gap-2 text-xs"
      >
        <span className="min-w-0 truncate" title={ask.failure}>
          Not sent{ask.failure ? `: ${ask.failure}` : ''}
        </span>
        {retry ? (
          <Press label="Try again" showLabel="always" onClick={retry} />
        ) : null}
      </span>
    )
  }
  const word = hints[ask.phase]
  if (word) {
    return (
      <span
        role="status"
        className={cn(
          'flex min-w-0 items-center gap-1.5 text-xs',
          ask.phase === 'confirmed' ? 'text-success' : 'text-foreground-alt',
        )}
      >
        {ask.phase === 'confirmed' ? <LuCheck className="size-3.5" /> : null}
        <span className="min-w-0 truncate">
          {ask.phase === 'confirmed' ? word : (ask.note ?? word)}
        </span>
      </span>
    )
  }
  if (hold) {
    return (
      <span role="status" className="text-warning min-w-0 truncate text-xs">
        {hold}
      </span>
    )
  }
  return null
}

// Counter is the step between asks: up and down, and the place rolling
// like an odometer as it changes.
function Counter({
  at,
  count,
  onGo,
}: {
  at: number
  count: number
  onGo: (at: number) => void
}) {
  return (
    <span className="text-foreground-alt flex shrink-0 items-center gap-0.5">
      <Press
        label="Previous question"
        showLabel="never"
        icon={<LuChevronUp className="size-3.5" />}
        disabled={at <= 0}
        onClick={() => onGo(at - 1)}
      />
      <span className="inline-flex items-center text-xs font-medium tabular-nums">
        <RollingDigits value={`${at + 1} / ${count}`} />
      </span>
      <Press
        label="Next question"
        showLabel="never"
        icon={<LuChevronDown className="size-3.5" />}
        disabled={at >= count - 1}
        onClick={() => onGo(at + 1)}
      />
    </span>
  )
}

// ROLL_MS is how long one digit takes to roll to its new value.
const ROLL_MS = 350

// RollingDigits shows value, each changed character rolling up as the
// number grows and down as it shrinks. The roll is a transform, so it
// stays still under reduced motion.
function RollingDigits({ value }: { value: string }) {
  // shown is the roll in flight, rolled whether it has moved, and last the
  // value the previous roll ended on.
  const [shown, setShown] = useState({ from: value, to: value, up: true })
  const [rolled, setRolled] = useState(true)
  const last = useRef(value)

  // Start a roll when the value changes, and settle it after ROLL_MS.
  useEffect(() => {
    // Roll from the previous value, up when the place grows.
    if (last.current === value) return
    const from = last.current
    last.current = value
    setShown({ from, to: value, up: parseInt(value) >= parseInt(from) })
    setRolled(false)
    const frame = requestAnimationFrame(() =>
      requestAnimationFrame(() => setRolled(true)),
    )
    const done = setTimeout(
      () => setShown({ from: value, to: value, up: true }),
      ROLL_MS,
    )
    return () => {
      cancelAnimationFrame(frame)
      clearTimeout(done)
    }
  }, [value])

  // Draw each place: still where its digit holds, rolling where it moved.
  const { from, to, up } = shown
  return (
    <>
      {Array.from(to, (c, i) => {
        // A place whose digit held draws it still.
        const was = from[i] ?? ''
        if (was === c) {
          return (
            // A counter's characters keep their place; the place is the key.
            // oxlint-disable-next-line react-doctor/no-array-index-as-key
            <span key={i}>{c}</span>
          )
        }
        const [top, bottom] = up ? [was, c] : [c, was]
        const y = up === rolled ? '-1em' : '0'
        return (
          <span
            // A rolling place remounts when either of its digits changes.
            // oxlint-disable-next-line react-doctor/no-array-index-as-key
            key={`${i}${was}${c}`}
            className="relative inline-block h-[1em] overflow-hidden leading-[1em]"
          >
            <span
              className="flex translate-y-(--roll-y) flex-col motion-safe:transition-transform motion-safe:duration-300"
              style={{ '--roll-y': y }}
            >
              <span className="h-[1em]">{top}</span>
              <span className="h-[1em]">{bottom}</span>
            </span>
          </span>
        )
      })}
    </>
  )
}
