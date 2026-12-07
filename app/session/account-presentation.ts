import type { SessionMetadata } from '@s4wave/core/session/session.pb.js'

// accountCreatedLabel formats a creation time to the minute, so two accounts
// created on the same day still read apart.
function accountCreatedLabel(createdAt: bigint | number): string {
  return new Date(Number(createdAt)).toLocaleString(undefined, {
    month: 'short',
    day: 'numeric',
    year: 'numeric',
    hour: 'numeric',
    minute: '2-digit',
  })
}

// accountName returns the name a person gave the account, or its cloud
// username, or an empty string for an unnamed local account.
export function accountName(
  metadata: SessionMetadata | null | undefined,
): string {
  return metadata?.displayName || metadata?.cloudEntityId || ''
}

// accountTitle returns the account label shown by selection surfaces. An
// unnamed account is labeled by its kind, and accountDescription tells two
// such accounts apart by when they were created.
export function accountTitle(
  metadata: SessionMetadata | null | undefined,
  sessionIndex: number,
): string {
  const name = accountName(metadata)
  if (name) return name
  if (!metadata) return `Session ${sessionIndex}`
  return metadata.providerId === 'spacewave' ? 'Cloud account' : 'Local account'
}

// accountDescription returns the detail line shown under accountTitle: the
// provider, then what tells the account apart, such as its cloud username or
// when an unnamed account was created, and whether a local account was
// created with a cloud identity.
export function accountDescription(
  metadata: SessionMetadata | null | undefined,
): string {
  const isCloudProvider = metadata?.providerId === 'spacewave'
  const name = accountName(metadata)
  const parts = [
    metadata?.providerDisplayName || (isCloudProvider ? 'Cloud' : 'Local'),
  ]
  const entity = metadata?.cloudEntityId
  if (isCloudProvider && entity && entity !== name) parts.push(entity)
  if (!name && metadata?.createdAt) {
    parts.push(`created ${accountCreatedLabel(metadata.createdAt)}`)
  }
  if (!isCloudProvider && metadata?.cloudAccountId) {
    parts.push('linked to cloud')
  }
  return parts.join(' · ')
}
