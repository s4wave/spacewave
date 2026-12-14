import type { KvKeyEntry } from '@s4wave/sdk/kv/kv.js'

// KvKeyRow is a key-list row: the entry plus its decoded text label.
export interface KvKeyRow extends KvKeyEntry {
  // label is the key rendered as UTF-8 text for display and filtering.
  label: string
}

// KvWrite is the press a write came from: adding a key, saving a changed
// value, or deleting a key.
export type KvWrite = 'create' | 'save' | 'delete'

// KvWriteError is a failed write: the press it came from and the store's own
// words for the failure.
export interface KvWriteError {
  write: KvWrite
  message: string
}

// kvWriteLeads name what did not happen before the store's own words.
const kvWriteLeads: Record<KvWrite, string> = {
  create: "The key wasn't added",
  save: "Your change didn't save",
  delete: "The key wasn't deleted",
}

// kvWriteErrorText words a failed write for the owner: what did not happen,
// then the store's own words.
export function kvWriteErrorText(err: KvWriteError): string {
  return `${kvWriteLeads[err.write]}: ${err.message}`
}
