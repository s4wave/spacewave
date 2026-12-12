import { escapeObjectKey } from '@s4wave/sdk/space/object-uri.js'

// gitCloneAddress is the spacewave:// address Git clones the repository
// object from: spacewave:///u/<session>/so/<space>/-/<key>, with the Space and
// key escaped for ParseSpacewaveURI, the Git remote's parser. It is null
// without a session, Space or key.
export function gitCloneAddress(
  sessionIndex: number,
  spaceId: string | undefined,
  objectKey: string,
): string | null {
  if (!sessionIndex || !spaceId || !objectKey) return null
  return `spacewave:///u/${sessionIndex}/so/${encodeURIComponent(spaceId)}/-/${escapeObjectKey(objectKey)}`
}
