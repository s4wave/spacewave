// Adapted from Beautiful UI's ApprovalCard
// (https://www.beautifului.dev/#approval-card).
// Copyright (c) 2026 Shane Levine. Licensed under the MIT License; the full
// license text is in ATTRIBUTION.md.
// SPDX-License-Identifier: MIT
import type { ReactNode } from 'react'

/**
 * ApprovalPhase is where one ask stands, as its owner reports it: open, its
 * answer sending, failed with the answer kept for a retry, confirmed,
 * closed by an answer elsewhere or a dismissal, or expired.
 */
export type ApprovalPhase =
  | 'open'
  | 'sending'
  | 'failed'
  | 'confirmed'
  | 'closed'
  | 'expired'

/** ApprovalAsk is one ask the card answers. */
export type ApprovalAsk = {
  key: string
  /** title is the ask as a heading; leave it out when the page shows it. */
  title?: string
  /** kind picks one option, which sends at once, or checks several. */
  kind: 'radio' | 'check'
  options: readonly string[]
  /** words is the hint on the own-words line; without it there is none. */
  words?: string
  phase: ApprovalPhase
  /** failure says why the last answer was not recorded. */
  failure?: string
  /** note says what became of a closed or expired ask. */
  note?: string
  /** mark adds a tag after an option, such as Recommended. */
  mark?: (option: string) => ReactNode
}

/** ApprovalAnswer is an answer: the options picked and the own words. */
export type ApprovalAnswer = { options: string[]; text: string }

/** ApprovalDraft is one ask's answer while it is written. */
export type ApprovalDraft = { picked: readonly string[]; text: string }

/** ApprovalState is what the card owns: the ask on screen and each draft. */
export type ApprovalState = {
  at: number
  drafts: Readonly<Record<string, ApprovalDraft>>
}

/** ApprovalAction is one change to the card's own state. */
export type ApprovalAction =
  | { type: 'go'; at: number }
  | { type: 'pick'; key: string; kind: 'radio' | 'check'; option: string }
  | { type: 'text'; key: string; kind: 'radio' | 'check'; text: string }

const empty: ApprovalDraft = { picked: [], text: '' }

/** emptyApproval is a card on its first ask with nothing written. */
export const emptyApproval: ApprovalState = { at: 0, drafts: {} }

/**
 * reduceApproval moves the card: go shows another ask; a radio pick
 * replaces the draft with the option, a check pick toggles one option, and
 * typing on a radio ask clears its pick, since the words then answer it.
 */
export function reduceApproval(
  state: ApprovalState,
  action: ApprovalAction,
): ApprovalState {
  if (action.type === 'go') return { ...state, at: action.at }
  const draft = state.drafts[action.key] ?? empty
  const next: ApprovalDraft =
    action.type === 'text'
      ? {
          picked: action.kind === 'radio' ? [] : draft.picked,
          text: action.text,
        }
      : action.kind === 'radio'
        ? { picked: [action.option], text: '' }
        : {
            picked: draft.picked.includes(action.option)
              ? draft.picked.filter((o) => o !== action.option)
              : [...draft.picked, action.option],
            text: draft.text,
          }
  return { ...state, drafts: { ...state.drafts, [action.key]: next } }
}

/**
 * draftOf is the draft an ask shows: its own while it may take or carries
 * an answer, and none once it is answered, closed or expired, so a closed
 * ask drops its draft with its controls.
 */
export function draftOf(state: ApprovalState, ask: ApprovalAsk): ApprovalDraft {
  return ask.phase === 'open' ||
    ask.phase === 'failed' ||
    ask.phase === 'sending'
    ? (state.drafts[ask.key] ?? empty)
    : empty
}

/** answerOf is the draft as an answer, or undefined while it holds none. */
export function answerOf(draft: ApprovalDraft): ApprovalAnswer | undefined {
  const text = draft.text.trim()
  if (!draft.picked.length && !text) return undefined
  return { options: [...draft.picked], text }
}
