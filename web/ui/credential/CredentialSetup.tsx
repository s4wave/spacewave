// Adapted from Beautiful UI's CredentialSetup
// (https://www.beautifului.dev/#credential-setup).
// Copyright (c) 2026 Shane Levine. Licensed under the MIT License; the full
// license text is in ATTRIBUTION.md.
// SPDX-License-Identifier: MIT
import {
  useId,
  useRef,
  useState,
  type ClipboardEvent,
  type ReactNode,
} from 'react'
import { LuArrowUpRight } from 'react-icons/lu'

import { cn } from '@s4wave/web/style/utils.js'

import { Press } from '@s4wave/web/ui/Press.js'
import { Fold } from '@s4wave/web/ui/Fold.js'
import { Shimmer } from '@s4wave/web/ui/Shimmer.js'

import { maskKey, placeKey } from './credential-setup.js'
import type {
  CredentialField,
  CredentialPhase,
  Credentials,
} from './credential-setup.js'

export type {
  CredentialField,
  CredentialPhase,
  Credentials,
} from './credential-setup.js'

/**
 * CredentialSetup connects a service by hand: one field per key, and
 * Connect. The owner holds the values and the phase and checks the keys
 * with the service; refusal is what the service said, beside the field it
 * names. The card checks each value's form before handing the keys on,
 * moves a key pasted into the wrong field to its own with a note, and,
 * connected, folds the form away to the masked keys. Enter in a field
 * connects. The card holds no form element, so it may sit in a host's.
 */
export function CredentialSetup({
  title,
  connectedTitle,
  logo,
  link,
  fields,
  values,
  phase,
  refusal,
  checking = 'Checking the keys…',
  connect = 'Connect',
  className,
  onChange,
  onConnect,
  onReplace,
  onCancel,
}: {
  title: string
  connectedTitle: string
  logo?: ReactNode
  /** link opens the service's console, where the keys are. */
  link?: { href: string; label: string }
  fields: readonly CredentialField[]
  values: Credentials
  phase: CredentialPhase
  /**
   * refusal is what the service said of the keys it last checked, beside
   * the field it names or the first. The owner drops it on onChange and
   * onConnect, since it speaks of keys no longer on the form.
   */
  refusal?: { field?: string; text: string }
  checking?: string
  connect?: string
  className?: string
  onChange: (values: Credentials) => void
  onConnect: (values: Credentials) => void
  /** onReplace offers Replace keys once connected. */
  onReplace?: () => void
  /** onCancel offers Cancel while editing, to keep the stored keys. */
  onCancel?: () => void
}) {
  // errors are the card's own findings at Connect; moved is the field a
  // misplaced key went to. Both clear as the person edits.
  const [errors, setErrors] = useState<Readonly<Record<string, string>>>({})
  const [moved, setMoved] = useState<string>()
  const inputs = useRef(new Map<string, HTMLInputElement>())
  const id = useId()
  const connected = phase === 'connected'
  const busy = phase === 'checking'

  // edit writes one field and clears what was said about it.
  const edit = (next: Credentials, field: string) => {
    setErrors(({ [field]: _, ...rest }) => rest)
    setMoved(undefined)
    onChange(next)
  }

  // paste moves a key with another field's shape to that field.
  const paste = (field: string, e: ClipboardEvent<HTMLInputElement>) => {
    // Find where the pasted key belongs; a key for this field pastes as usual.
    if (busy) return
    const placed = placeKey(
      fields,
      values,
      field,
      e.clipboardData.getData('text'),
    )
    if (!placed.moved) return

    // Put it in its own field, say so there, and follow it.
    e.preventDefault()
    setErrors(({ [placed.moved!]: _, ...rest }) => rest)
    setMoved(placed.moved)
    onChange(placed.values)
    inputs.current.get(placed.moved)?.focus({ preventScroll: true })
  }

  // submit checks each value's form, then hands the keys to the owner.
  const submit = () => {
    // Ask each field what is wrong with its value.
    if (busy) return
    const found = Object.fromEntries(
      fields.flatMap((f) => {
        const text = f.check?.((values[f.key] ?? '').trim())
        return text ? [[f.key, text]] : []
      }),
    )

    // Say each finding beside its field and go to the first one.
    setErrors(found)
    setMoved(undefined)
    const first = fields.find((f) => found[f.key])
    if (first) {
      inputs.current.get(first.key)?.focus({ preventScroll: true })
      return
    }

    // Every value has its form, so the owner takes the trimmed keys.
    onConnect(
      Object.fromEntries(
        fields.map((f) => [f.key, (values[f.key] ?? '').trim()]),
      ),
    )
  }

  return (
    <div
      className={cn(
        'bg-popover border-popover-border text-popover-foreground flex min-w-0 flex-col rounded-lg border',
        className,
      )}
    >
      <div className="flex min-h-11 items-center gap-2.5 px-4 pt-3">
        {logo ? (
          <span
            aria-hidden
            className="flex size-5 shrink-0 items-center justify-center"
          >
            {logo}
          </span>
        ) : null}
        <h3
          aria-live="polite"
          className="text-foreground m-0 min-w-0 flex-1 truncate text-sm font-medium"
        >
          {connected ? connectedTitle : title}
        </h3>
        {connected && onReplace ? (
          <Press label="Replace keys" showLabel="always" onClick={onReplace} />
        ) : !connected && link ? (
          <a
            href={link.href}
            target="_blank"
            rel="noreferrer"
            className="text-foreground-alt hover:text-foreground hover:bg-foreground/5 focus-visible:outline-brand -mr-1.5 inline-flex h-7 items-center gap-1 rounded-md px-1.5 text-xs font-medium transition-colors focus-visible:outline-2"
          >
            {link.label}
            <LuArrowUpRight aria-hidden className="size-3" />
          </a>
        ) : null}
      </div>

      <Fold open={!connected}>
        <div
          role="group"
          aria-label={title}
          className="flex flex-col gap-3.5 p-4"
        >
          {fields.map((f) => {
            const fid = `${id}-${f.key}`
            const error =
              errors[f.key] ??
              (refusal && (refusal.field ?? fields[0]?.key) === f.key
                ? refusal.text
                : undefined)
            const note =
              error ??
              (moved === f.key
                ? `That was your ${f.label.toLowerCase()}, so it moved here.`
                : undefined)
            return (
              <div key={f.key}>
                <label
                  htmlFor={fid}
                  className="mb-1.5 flex items-baseline justify-between gap-2 text-xs"
                >
                  <span className="text-foreground font-medium">{f.label}</span>
                  {f.where ? (
                    <span className="text-foreground-alt truncate">
                      {f.where}
                    </span>
                  ) : null}
                </label>
                <input
                  id={fid}
                  type={f.secret ? 'password' : 'text'}
                  ref={(el) => {
                    if (el) inputs.current.set(f.key, el)
                    else inputs.current.delete(f.key)
                  }}
                  value={values[f.key] ?? ''}
                  readOnly={busy}
                  onPaste={(e) => paste(f.key, e)}
                  onKeyDown={(e) => {
                    if (e.key !== 'Enter') return
                    e.preventDefault()
                    submit()
                  }}
                  onChange={(e) =>
                    edit({ ...values, [f.key]: e.target.value }, f.key)
                  }
                  autoComplete="off"
                  spellCheck={false}
                  aria-invalid={!!error || undefined}
                  aria-describedby={`${fid}-note`}
                  placeholder={f.placeholder}
                  className={cn(
                    'bg-background-primary text-foreground placeholder:text-foreground-alt/45 h-8 w-full rounded-md border px-2.5 font-mono text-xs transition-colors outline-none',
                    error
                      ? 'border-error'
                      : 'border-foreground/12 focus:border-brand',
                    busy && 'opacity-70',
                  )}
                />
                <div aria-live="polite" id={`${fid}-note`}>
                  <Fold open={!!note}>
                    <p
                      className={cn(
                        'm-0 pt-1.5 text-xs leading-4',
                        error ? 'text-error' : 'text-foreground-alt',
                      )}
                    >
                      {note}
                    </p>
                  </Fold>
                </div>
              </div>
            )
          })}
          <div className="flex min-h-7 items-center justify-end gap-1.5">
            {busy ? (
              <span role="status" className="mr-auto text-xs font-medium">
                <Shimmer active>{checking}</Shimmer>
              </span>
            ) : null}
            {onCancel && !busy ? (
              <Press label="Cancel" showLabel="always" onClick={onCancel} />
            ) : null}
            <Press
              label={connect}
              showLabel="always"
              primary
              aria-disabled={busy || undefined}
              onClick={submit}
              className={cn(busy && 'opacity-50')}
            />
          </div>
        </div>
      </Fold>

      <Fold open={connected}>
        <dl className="m-0 flex flex-col gap-2 px-4 pt-2 pb-4 text-xs">
          {fields.map((f) => (
            <div
              key={f.key}
              className="flex items-baseline justify-between gap-3"
            >
              <dt className="text-foreground-alt">{f.label}</dt>
              <dd className="text-foreground m-0 font-mono">
                {connected ? maskKey(values[f.key] ?? '') : null}
              </dd>
            </div>
          ))}
        </dl>
      </Fold>
    </div>
  )
}
