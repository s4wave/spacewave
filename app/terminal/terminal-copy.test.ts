import { describe, expect, it } from 'vitest'

import {
  TerminalFrameKind,
  TerminalSessionState,
} from '@s4wave/sdk/terminal/terminal.pb.js'

import {
  sshTrustFacts,
  sshTrustLead,
  terminalOpenFailure,
  terminalStateLabel,
  terminalStatusFailure,
} from './terminal-copy.js'

describe('terminal copy', () => {
  it('labels every session state in plain words', () => {
    expect(terminalStateLabel(TerminalSessionState.UNKNOWN)).toBe(
      'Not connected',
    )
    expect(terminalStateLabel(undefined)).toBe('Not connected')
    expect(terminalStateLabel(TerminalSessionState.CONNECTING)).toBe(
      'Connecting',
    )
    expect(terminalStateLabel(TerminalSessionState.ACTIVE)).toBe('Connected')
    expect(terminalStateLabel(TerminalSessionState.FAILED)).toBe('Failed')
    expect(terminalStateLabel(TerminalSessionState.CLOSED)).toBe('Ended')
    expect(terminalStateLabel(TerminalSessionState.DISCONNECTED)).toBe(
      'Disconnected',
    )
  })

  it('keeps the error text after a plain lead-in', () => {
    expect(terminalOpenFailure('access denied')).toBe(
      "Couldn't open this terminal: access denied",
    )
    expect(terminalStatusFailure('stream reset')).toBe(
      "Couldn't load this terminal's status: stream reset",
    )
  })

  it('names the host and what to check in the trust lead', () => {
    expect(sshTrustLead('prod.internal')).toContain(
      'first time this terminal connects to prod.internal',
    )
    expect(sshTrustLead('prod.internal')).toContain('fingerprint')
    expect(sshTrustLead(undefined)).toContain('connects to this host')
  })

  it('lists the host key fingerprint first and fills a missing value', () => {
    const facts = sshTrustFacts({
      kind: TerminalFrameKind.SSH_HOST_KEY_TRUST_CHALLENGE,
      sshTrustHost: 'prod.internal',
      sshTrustSha256Fingerprint: 'SHA256:abc123',
    })
    expect(facts.map((f) => f.label)).toEqual([
      'Host',
      'Fingerprint',
      'Key type',
      'Public key',
    ])
    expect(facts[1].value).toBe('SHA256:abc123')
    expect(facts[2].value).toBe('Not sent by the host')
  })
})
