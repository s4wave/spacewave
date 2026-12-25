// safeTerminalFailureDetail turns a terminal stream error into one plain
// sentence that says what went wrong and what to check. The raw error can
// carry host addresses, user names and key paths, so it is classified rather
// than shown.
export function safeTerminalFailureDetail(rawError?: string): string {
  const normalized = rawError?.toLowerCase() ?? ''
  if (normalized.includes('cli-session-failed')) {
    return 'The connection to the Spacewave command line ended. Retry to start a new one.'
  }
  if (normalized.includes('native runtime')) {
    return "This browser can't make SSH connections. Open this terminal in the Spacewave desktop app, or run it on one of your devices."
  }
  if (
    normalized.includes('runtime context') ||
    normalized.includes('runtime-unavailable')
  ) {
    return "This window can't run the built-in terminal. Use the spacewave command in your computer's terminal, or open Spacewave in the desktop app."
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
    return "The SSH host couldn't be reached. Check its address and your network connection, then retry."
  }
  if (
    normalized.includes('host key') &&
    (normalized.includes('not pinned') || normalized.includes('not trusted'))
  ) {
    return "The host's key wasn't trusted, so Spacewave didn't connect. Check that you're reaching the right host, then retry."
  }
  if (
    normalized.includes('parse ssh private key') ||
    (normalized.includes('private key') && normalized.includes('invalid'))
  ) {
    return "The SSH private key couldn't be used. Check the key and its passphrase in the host settings."
  }
  return "The terminal couldn't start. Check the host settings, then retry."
}
