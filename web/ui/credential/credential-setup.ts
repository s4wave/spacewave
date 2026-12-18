// Adapted from Beautiful UI's CredentialSetup
// (https://www.beautifului.dev/#credential-setup).
// Copyright (c) 2026 Shane Levine. Licensed under the MIT License; the full
// license text is in ATTRIBUTION.md.
// SPDX-License-Identifier: MIT
/**
 * CredentialField is one key the service hands out. where names the page
 * of the service's console that shows it. shape recognizes the key by its
 * form, so a key pasted into another field moves to its own; check names
 * what is wrong with a value, in words that say what to copy instead.
 */
export type CredentialField = {
  key: string
  label: string
  where?: string
  placeholder?: string
  shape?: (raw: string) => boolean
  check?: (raw: string) => string | undefined
  /** secret keeps the value out of sight while it is typed. */
  secret?: boolean
}

/**
 * CredentialPhase is where the keys stand, as the owner reports it:
 * editing, checked with the service, or connected.
 */
export type CredentialPhase = 'editing' | 'checking' | 'connected'

/** Credentials are the fields' values by field key. */
export type Credentials = Readonly<Record<string, string>>

/** maskKey shows a stored key as dots and its last four characters. */
export function maskKey(value: string): string {
  return `••••••••${value.slice(-4)}`
}

/**
 * placeKey decides where a value received by one field belongs: the field
 * whose shape it has, or the field that received it. It returns the new
 * values and the field the value moved to, if it moved.
 */
export function placeKey(
  fields: readonly CredentialField[],
  values: Credentials,
  into: string,
  raw: string,
): { values: Credentials; moved?: string } {
  // A value in the shape of another field's key goes to that field.
  const value = raw.trim()
  const own = fields.find((f) => f.key !== into && f.shape?.(value))
  const target = own?.key ?? into
  return {
    values: { ...values, [target]: value },
    moved: own?.key,
  }
}
