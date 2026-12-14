// The pair page as the person joining another Device's account sees it.

type Screen = {
  mode: string
  step: string
  field: string
  ready: boolean
  status: string
  offer: string
  link: string
  result: string
  peer: string
  differ: boolean
}

export const title = 'Pair page: what the joining person sees'

const verify: Record<string, string> = {
  progress: 'Connecting to the other device',
  choosing: 'Choose the account',
  emoji: 'Compare the emoji',
  waitRemote: 'Waiting for the other device',
  enrolling: 'Linking this device',
  failed: 'Pairing failed, Try again',
}

export const state = (v: Screen) => {
  switch (v.step) {
    case 'enter':
      if (v.field === 'refused') return 'Code refused, enter another'
      return v.field === 'empty' ? 'Enter the code' : 'Code entered'
    case 'resolving':
      return 'Connecting'
    case 'direct':
      return 'Paste or scan the offer'
    case 'accepting':
      return 'Accepting the offer'
    case 'answer':
      return 'Share this response'
    case 'verify':
      return verify[v.status] ?? v.status
    default:
      if (v.result === 'ok') return 'Linked, Open account'
      return v.result === 'failed' ? 'Finishing failed, Try again' : 'Finishing'
  }
}

const steps: Record<string, string> = {
  Type: 'types the code',
  Paste: 'pastes the offer',
  PressConnect: 'presses Connect',
  PressUseQr: 'presses Use a QR code or link',
  PressAccept: 'presses Accept offer',
  PressChoose: 'chooses the account',
  PressApprove: 'confirms the emoji match',
  PressStop: 'cancels',
  PressRetry: 'starts over',
  Resolved: 'the relay answers',
  Accepted: 'the offer is accepted',
  Linked: 'the direct link comes up',
  NoticeLinkFailure: 'the direct link failed',
  Exchange: 'the accounts cross',
  ConnTimeout: 'the other device did not connect in time',
  ExchangeEnds: 'the exchange ends',
  OtherApproves: 'the other person confirms',
  Enrolled: 'enrollment completes',
  Confirmed: 'the account answers',
}

export const step = (action: string, from: Screen, to: Screen) => {
  // A step that keeps the drawn state draws no edge.
  if (state(from) === state(to)) return null
  return steps[action.replace(/\(.*$/, '')] ?? null
}
