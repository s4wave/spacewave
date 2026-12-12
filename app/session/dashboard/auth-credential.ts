import type { EntityCredential } from '@s4wave/core/session/session.pb.js'

// AuthCredential is the resolved signing credential.
export type AuthCredential =
  | { type: 'tracker' }
  | { type: 'password'; password: string }
  | { type: 'pem'; pemData: Uint8Array }

// buildEntityCredential converts a resolved UI auth credential into an
// EntityCredential request payload, or returns nil when tracker-backed
// unlocked signers should authorize the mutation instead.
export function buildEntityCredential(
  credential: AuthCredential,
): EntityCredential | undefined {
  if (credential.type === 'tracker') {
    return undefined
  }
  if (credential.type === 'password') {
    return { credential: { case: 'password', value: credential.password } }
  }
  return {
    credential: { case: 'pemPrivateKey', value: credential.pemData },
  }
}
