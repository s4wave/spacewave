import {
  SshHostProbeState,
  type SshHost,
} from '@s4wave/sdk/sshhost/sshhost.pb.js'

export interface CanonicalSshConnectionStatus {
  state: 'connecting' | 'ready' | 'failed' | 'unknown'
  label: 'Checking' | 'Connected' | 'Connection failed' | 'Not checked yet'
  detail: string
  observedAt?: Date
}

export function projectSshConnectionStatus(
  lastStatus: SshHost['lastStatus'] | undefined,
  loading = false,
): CanonicalSshConnectionStatus {
  const error = lastStatus?.error?.trim() ?? ''
  const message = lastStatus?.message?.trim() ?? ''
  const hasTimeout = /timeout|timed out|deadline/i.test(`${error} ${message}`)
  if (loading && !lastStatus) {
    return {
      state: 'connecting',
      label: 'Checking',
      detail: 'Checking that the host answers and is the one you trusted.',
    }
  }
  if (error || hasTimeout || lastStatus?.state === SshHostProbeState.FAILED) {
    const detail = hasTimeout
      ? 'The last connection attempt timed out. Check the host and network, then try again.'
      : /auth|credential|permission|denied/i.test(`${error} ${message}`)
        ? 'The host did not accept the sign-in. Check the username and the saved key or password.'
        : 'The last connection attempt failed. Check the connection details and try again.'
    return {
      state: 'failed',
      label: 'Connection failed',
      detail,
      observedAt: lastStatus?.observedAt,
    }
  }
  if (lastStatus?.state === SshHostProbeState.READY) {
    return {
      state: 'ready',
      label: 'Connected',
      detail: "Connected, and the host's identity matches the one you trusted.",
      observedAt: lastStatus.observedAt,
    }
  }
  return {
    state: 'unknown',
    label: 'Not checked yet',
    detail: 'Spacewave has not finished a connection check yet.',
    observedAt: lastStatus?.observedAt,
  }
}
