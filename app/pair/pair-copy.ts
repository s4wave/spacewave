// PairFailure is a failed pairing step: a plain lead-in naming what was
// tried, then the error's own words when there are any.
export interface PairFailure {
  lead: string
  detail?: string
}

// PAIR_ACCEPT_FAILED leads a failure to accept the other device's offer.
export const PAIR_ACCEPT_FAILED =
  "Couldn't accept the offer from the other device."

// PAIR_CONNECTION_LOST leads a failure while waiting for the other device.
export const PAIR_CONNECTION_LOST = 'Lost the connection to the other device.'

// PAIR_CONNECT_FAILED leads a failure to connect after sharing the response.
export const PAIR_CONNECT_FAILED = "Couldn't connect to the other device."

// pairFailure builds a PairFailure from a lead-in and a thrown value, keeping
// the error's own words as its detail.
export function pairFailure(lead: string, err: unknown): PairFailure {
  const detail =
    err instanceof Error ? err.message : typeof err === 'string' ? err : ''
  return detail ? { lead, detail } : { lead }
}
