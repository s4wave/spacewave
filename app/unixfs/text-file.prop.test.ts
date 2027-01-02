import * as fc from 'fast-check'
import type { Command } from 'fast-check'
import { describe, expect, it } from 'vitest'

import {
  OutcomeTracker,
  runSyncModelProperty,
} from '@s4wave/web/test/state-machine.js'

import {
  changeOf,
  decodeText,
  deriveTextFileView,
  encodeText,
  initialTextFileState,
  reduceTextFile,
  type TextContent,
  type TextFileEvent,
  type TextFileState,
  type TextPreview,
} from './text-file.js'

// Stateful fast-check property suite for UnixFS text-file editing. Exercises
// arbitrary interleavings of reads, edits, typing, plain saves, save-overs,
// store refusals, back-reads, discards, and theirs toggles, checking reducer
// safety invariants and deriveTextFileView press contracts at every step.

interface TextFileReal {
  state: TextFileState
}

interface TextFileModel {
  nextReadId: number
  lastVersion: number
}

const TEXTS = ['', 'alpha', 'alpha\nbeta', 'gamma', '\uFEFFbom\nline'] as const
const PREVIEWS: (TextPreview | null)[] = [null, 'large', 'encoding', 'endings']

function versionBytes(id: number): Uint8Array {
  return new Uint8Array([id & 0xff, (id >> 8) & 0xff])
}

function sameVersion(a: Uint8Array, b: Uint8Array): boolean {
  return a.length === b.length && a.every((byte, i) => byte === b[i])
}

function checkInvariants(state: TextFileState, label: string): void {
  const { draft, seen } = state

  // Derive views across writable/loading/error combinations to verify press
  // contracts hold in every reachable state.
  for (const writable of [false, true]) {
    for (const loading of [false, true]) {
      const view = deriveTextFileView(
        { value: seen, loading, error: null },
        state,
        writable,
      )
      if (draft) {
        if (view.state !== 'editing') {
          throw new Error(`${label}: draft active but view is ${view.state}`)
        }
        const changed = changeOf(draft, seen)
        if (draft.saving) {
          if (view.presses.length !== 1 || view.presses[0] !== 'saving') {
            throw new Error(
              `${label}: saving draft offered presses ${JSON.stringify(view.presses)}`,
            )
          }
        } else {
          if (!view.presses.includes('discard')) {
            throw new Error(
              `${label}: idle draft missing discard press: ${JSON.stringify(view.presses)}`,
            )
          }
          const dirty = draft.dirty
          const hasSave = view.presses.includes('save')
          const hasSaveOver = view.presses.includes('saveover')
          if (hasSave && hasSaveOver) {
            throw new Error(
              `${label}: offered both save and saveover simultaneously`,
            )
          }
          if (dirty && changed && !hasSaveOver) {
            throw new Error(
              `${label}: dirty conflicted draft missing saveover press`,
            )
          }
          if (dirty && !changed && !hasSave) {
            throw new Error(`${label}: dirty clean draft missing save press`)
          }
          if (!dirty && (hasSave || hasSaveOver)) {
            throw new Error(`${label}: clean draft offered save press`)
          }
          if (changed?.text != null) {
            const wantToggle = draft.theirs ? 'mine' : 'theirs'
            if (!view.presses.includes(wantToggle)) {
              throw new Error(`${label}: missing ${wantToggle} toggle press`)
            }
          }
        }
      } else if (seen) {
        if (view.state !== 'shown') {
          throw new Error(`${label}: seen present but view is ${view.state}`)
        }
        const canEdit = writable && !seen.preview && !loading
        const hasEdit = view.presses.includes('edit')
        if (hasEdit !== canEdit) {
          throw new Error(
            `${label}: edit press=${hasEdit}, expected ${canEdit} (writable=${writable}, preview=${seen.preview}, loading=${loading})`,
          )
        }
      } else if (view.state !== 'waiting') {
        throw new Error(`${label}: empty state rendered ${view.state}`)
      }
    }
  }
}

class TextFileEventCommand implements Command<TextFileModel, TextFileReal> {
  constructor(
    private readonly buildEvent: (
      model: TextFileModel,
      state: TextFileState,
    ) => TextFileEvent,
    private readonly name: string,
    private readonly tracker: OutcomeTracker,
  ) {}

  check(): boolean {
    return true
  }

  run(model: TextFileModel, real: TextFileReal): void {
    const prev = real.state
    const event = this.buildEvent(model, prev)
    const next = reduceTextFile(prev, event)
    real.state = next
    this.tracker.record(event.type)

    // Verify per-event safety invariants.
    switch (event.type) {
      case 'read': {
        const isReplaced = prev.replaced.some((v) =>
          sameVersion(v, event.content.version),
        )
        const isRefused =
          !!prev.draft?.refused &&
          sameVersion(prev.draft.from.version, event.content.version)
        if ((isReplaced || isRefused) && next !== prev) {
          throw new Error(`${this.name}: stale read mutated state`)
        }
        if (
          prev.draft?.saving &&
          next.draft &&
          !sameVersion(next.draft.from.version, prev.draft.from.version)
        ) {
          throw new Error(
            `${this.name}: read shifted draft.from while save was in flight`,
          )
        }
        break
      }
      case 'edit': {
        if ((prev.draft || !prev.seen || prev.seen.preview) && next !== prev) {
          throw new Error(
            `${this.name}: edit opened draft on invalid precondition`,
          )
        }
        if (!prev.draft && prev.seen && !prev.seen.preview && !next.draft) {
          throw new Error(`${this.name}: edit failed to open draft`)
        }
        break
      }
      case 'type': {
        if (
          (!prev.draft || prev.draft.saving || prev.draft.theirs) &&
          next !== prev
        ) {
          throw new Error(
            `${this.name}: type modified draft while saving or viewing theirs`,
          )
        }
        break
      }
      case 'save': {
        // Plain Save MUST NEVER start when another writer's version is known.
        const conflicted =
          prev.draft !== null && changeOf(prev.draft, prev.seen) !== null
        if (!event.over && conflicted && next.draft?.saving !== null) {
          throw new Error(
            `${this.name}: plain save started over another writer's version`,
          )
        }
        break
      }
      case 'saved': {
        if (prev.draft?.saving) {
          if (next.draft !== null || next.back.state !== 'idle') {
            throw new Error(
              `${this.name}: saved did not clear draft and reset back-read`,
            )
          }
          if (!next.seen || !sameVersion(next.seen.version, event.version)) {
            throw new Error(`${this.name}: saved did not publish new version`)
          }
        }
        break
      }
      case 'refused': {
        if (prev.draft?.saving === 'save') {
          if (
            !next.draft?.refused ||
            next.draft.saving !== null ||
            next.back.state !== 'reading'
          ) {
            throw new Error(
              `${this.name}: refused did not mark draft refused and start back-read`,
            )
          }
        } else if (next !== prev) {
          throw new Error(
            `${this.name}: refused mutated state outside a plain save`,
          )
        }
        break
      }
      case 'discard': {
        if (prev.draft?.saving && next !== prev) {
          throw new Error(`${this.name}: discard cleared a saving draft`)
        }
        break
      }
    }

    checkInvariants(next, this.name)
  }

  toString(): string {
    return this.name
  }
}

function buildTextFileCommands(
  tracker: OutcomeTracker,
): fc.Arbitrary<Command<TextFileModel, TextFileReal>>[] {
  const arbText = fc.constantFrom(...TEXTS)
  const arbPreview = fc.constantFrom(...PREVIEWS)
  const arbBool = fc.boolean()
  const arbVersionId = fc.integer({ min: 1, max: 6 })
  const arbReadDelta = fc.constantFrom(-1, 0, 1)

  return [
    fc
      .record({
        text: arbText,
        crlf: arbBool,
        preview: arbPreview,
        versionId: arbVersionId,
      })
      .map(
        ({ text, crlf, preview, versionId }) =>
          new TextFileEventCommand(
            () => {
              const content: TextContent = {
                text,
                crlf,
                preview,
                version: versionBytes(versionId),
              }
              return { type: 'read', content }
            },
            `read(v=${versionId},preview=${preview})`,
            tracker,
          ),
      ),
    fc.constant(
      new TextFileEventCommand(() => ({ type: 'edit' }), 'edit', tracker),
    ),
    fc
      .record({ dirty: arbBool, rev: fc.integer({ min: 0, max: 20 }) })
      .map(
        ({ dirty, rev }) =>
          new TextFileEventCommand(
            () => ({ type: 'type', dirty, rev }),
            `type(dirty=${dirty},rev=${rev})`,
            tracker,
          ),
      ),
    arbBool.map(
      (over) =>
        new TextFileEventCommand(
          () => ({ type: 'save', over }),
          `save(over=${over})`,
          tracker,
        ),
    ),
    fc
      .record({
        text: arbText,
        crlf: arbBool,
        versionId: arbVersionId,
      })
      .map(
        ({ text, crlf, versionId }) =>
          new TextFileEventCommand(
            () => ({
              type: 'saved',
              text,
              crlf,
              version: versionBytes(versionId),
            }),
            `saved(v=${versionId})`,
            tracker,
          ),
      ),
    fc.constant(
      new TextFileEventCommand(
        () => ({ type: 'save-failed', error: 'io error' }),
        'save-failed',
        tracker,
      ),
    ),
    fc.constant(
      new TextFileEventCommand(
        (model) => {
          model.nextReadId += 1
          return { type: 'refused', read: model.nextReadId }
        },
        'refused',
        tracker,
      ),
    ),
    fc.constant(
      new TextFileEventCommand(
        (model) => {
          model.nextReadId += 1
          return { type: 'back-reading', read: model.nextReadId }
        },
        'back-reading',
        tracker,
      ),
    ),
    fc
      .record({
        delta: arbReadDelta,
        text: arbText,
        crlf: arbBool,
        preview: arbPreview,
        versionId: arbVersionId,
      })
      .map(
        ({ delta, text, crlf, preview, versionId }) =>
          new TextFileEventCommand(
            (model) => ({
              type: 'back-read',
              read: Math.max(1, model.nextReadId + delta),
              content: {
                text,
                crlf,
                preview,
                version: versionBytes(versionId),
              },
            }),
            `back-read(delta=${delta},v=${versionId})`,
            tracker,
          ),
      ),
    arbReadDelta.map(
      (delta) =>
        new TextFileEventCommand(
          (model) => ({
            type: 'back-failed',
            read: Math.max(1, model.nextReadId + delta),
            error: 'read failed',
          }),
          `back-failed(delta=${delta})`,
          tracker,
        ),
    ),
    fc.constant(
      new TextFileEventCommand(() => ({ type: 'discard' }), 'discard', tracker),
    ),
    arbBool.map(
      (show) =>
        new TextFileEventCommand(
          () => ({ type: 'theirs', show }),
          `theirs(${show})`,
          tracker,
        ),
    ),
  ]
}

describe('reduceTextFile stateful properties', () => {
  it('preserves draft safety, stale suppression, and view presses', async () => {
    const tracker = new OutcomeTracker()
    await runSyncModelProperty<TextFileModel, TextFileReal>({
      commands: buildTextFileCommands(tracker),
      options: { numRuns: 250, maxCommands: 45 },
      setup: () => ({
        model: { nextReadId: 0, lastVersion: 0 },
        real: { state: initialTextFileState },
      }),
    })
    expect(tracker.count('read')).toBeGreaterThan(0)
    expect(tracker.count('edit')).toBeGreaterThan(0)
    expect(tracker.count('save')).toBeGreaterThan(0)
    expect(tracker.count('refused')).toBeGreaterThan(0)
  })

  it('round-trips every editable decodeText/encodeText byte sequence', async () => {
    await fc.assert(
      fc.property(
        fc.string({ maxLength: 60 }),
        fc.boolean(),
        (raw, useCrlf) => {
          // Normalize arbitrary strings to clean LF or CRLF so decodeText
          // classifies them as editable, then confirm encodeText matches bytes.
          const lf = raw.replaceAll('\r', '')
          const bytes = encodeText(lf, useCrlf)
          const decoded = decodeText(bytes, false)
          expect(decoded.preview).toBeNull()
          expect(decoded.text).toBe(lf)
          const reencoded = encodeText(decoded.text, decoded.crlf)
          expect(Array.from(reencoded)).toEqual(Array.from(bytes))
        },
      ),
      { numRuns: 200, seed: 0x5eed },
    )
  })
})
