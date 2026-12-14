import {
  TerminalSessionState,
  type TerminalFrame,
} from '@s4wave/sdk/terminal/terminal.pb.js'

// terminalStateLabels are the plain words the bar and Details show for a
// session state.
const terminalStateLabels: Record<TerminalSessionState, string> = {
  [TerminalSessionState.UNKNOWN]: 'Not connected',
  [TerminalSessionState.CONNECTING]: 'Connecting',
  [TerminalSessionState.ACTIVE]: 'Connected',
  [TerminalSessionState.FAILED]: 'Failed',
  [TerminalSessionState.CLOSED]: 'Ended',
  [TerminalSessionState.DISCONNECTED]: 'Disconnected',
}

// terminalStateLabel returns the plain word for a session state.
export function terminalStateLabel(state?: TerminalSessionState): string {
  return (
    terminalStateLabels[state ?? TerminalSessionState.UNKNOWN] ??
    'Not connected'
  )
}

// terminalOpenFailure leads the error that kept the terminal from opening.
export function terminalOpenFailure(message: string): string {
  return `Couldn't open this terminal: ${message}`
}

// terminalStatusFailure leads the error that stopped the session status from
// loading; the screen still works under it.
export function terminalStatusFailure(message: string): string {
  return `Couldn't load this terminal's status: ${message}`
}

// sshTrustLead says what the owner is deciding when an SSH host answers with
// a key the terminal has not seen.
export function sshTrustLead(host?: string): string {
  const name = host || 'this host'
  return `This is the first time this terminal connects to ${name}. Check that the fingerprint below matches the one its owner gave you. Once you trust it, Spacewave remembers the key and warns you if it changes.`
}

// SshTrustFact is one labelled line of the host key the owner checks.
export interface SshTrustFact {
  label: string
  value: string
}

// sshTrustFacts lists the host key a trust challenge carries, the
// fingerprint first since it is what the owner compares.
export function sshTrustFacts(challenge: TerminalFrame): SshTrustFact[] {
  const missing = 'Not sent by the host'
  return [
    { label: 'Host', value: challenge.sshTrustHost || missing },
    {
      label: 'Fingerprint',
      value: challenge.sshTrustSha256Fingerprint || missing,
    },
    { label: 'Key type', value: challenge.sshTrustAlgorithm || missing },
    { label: 'Public key', value: challenge.sshTrustPublicKey || missing },
  ]
}
