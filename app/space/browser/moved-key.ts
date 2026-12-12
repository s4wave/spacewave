// movedKey is key after a rename of oldKey to newKey with the keys below it:
// the new key for oldKey itself, the moved key for one below it, and key
// unchanged otherwise.
export function movedKey(key: string, oldKey: string, newKey: string): string {
  if (key === oldKey) return newKey
  if (!key.startsWith(oldKey + '/')) return key
  return newKey + key.slice(oldKey.length)
}
