export function safeTerminalFailureDetail(rawError?: string): string {
  const normalized = rawError?.toLowerCase() ?? ''
  if (normalized.includes('cli-session-failed')) {
    return 'The Spacewave CLI connection ended. Retry to start a new CLI session.'
  }
  if (normalized.includes('native runtime')) {
    return 'SSH needs a native connector. Open this terminal in the desktop app or use a managed Device.'
  }
  if (
    normalized.includes('runtime context') ||
    normalized.includes('runtime-unavailable')
  ) {
    return 'The Spacewave runtime is unavailable in this session. Try again.'
  }
  if (
    normalized.includes('ssh: unable to authenticate') ||
    normalized.includes('ssh: handshake failed: unable to authenticate')
  ) {
    return 'The SSH host rejected the username or credentials. Check the host settings, then retry.'
  }
  if (
    normalized.includes('connection refused') ||
    normalized.includes('actively refused')
  ) {
    return 'The SSH host refused the connection. Check that SSH is running and the host and port are correct.'
  }
  if (
    normalized.includes('no route to host') ||
    normalized.includes('network is unreachable') ||
    normalized.includes('i/o timeout') ||
    normalized.includes('timed out')
  ) {
    return 'The SSH host could not be reached. Check its address and network connection, then retry.'
  }
  if (
    normalized.includes('host key') &&
    (normalized.includes('not pinned') || normalized.includes('not trusted'))
  ) {
    return 'The SSH host key was not trusted. Verify the host identity before trying again.'
  }
  if (
    normalized.includes('parse ssh private key') ||
    (normalized.includes('private key') && normalized.includes('invalid'))
  ) {
    return 'The SSH private key could not be used. Check the key and passphrase in the host settings.'
  }
  return 'The terminal session could not start. Check the host settings, then retry.'
}
