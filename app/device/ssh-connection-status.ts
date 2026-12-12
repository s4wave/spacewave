import {
  SshHostProbeState,
  type SshHost,
} from '@s4wave/sdk/sshhost/sshhost.pb.js'

export interface CanonicalSshConnectionStatus {
  state: 'connecting' | 'ready' | 'failed' | 'unknown'
  label: 'Connecting' | 'Ready' | 'Failed' | 'Unknown'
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
      label: 'Connecting',
      detail: 'Checking the SSH endpoint and host-key trust.',
    }
  }
  if (error || hasTimeout || lastStatus?.state === SshHostProbeState.FAILED) {
    const detail = hasTimeout
      ? 'The last connection attempt timed out. Check the host and network, then try again.'
      : /auth|credential|permission|denied/i.test(`${error} ${message}`)
        ? 'The last connection attempt was not accepted. Check the username and credential.'
        : 'The last connection attempt failed. Check the connection details and try again.'
    return {
      state: 'failed',
      label: 'Failed',
      detail,
      observedAt: lastStatus?.observedAt,
    }
  }
  if (lastStatus?.state === SshHostProbeState.READY) {
    return {
      state: 'ready',
      label: 'Ready',
      detail: 'Connected and host key verified.',
      observedAt: lastStatus.observedAt,
    }
  }
  return {
    state: 'unknown',
    label: 'Unknown',
    detail: 'No connection check has completed yet.',
    observedAt: lastStatus?.observedAt,
  }
}
