import { useSyncExternalStore } from 'react'

// EXPERIMENTAL_FEATURES_STORAGE_KEY is the localStorage key that shows
// experimental features, such as experimental quickstarts and object creators,
// in a release build. A person turns it on from the developer console with
// localStorage.experimentalFeatures = true, or from the button an experimental
// quickstart's page offers. Dev builds always show them.
export const EXPERIMENTAL_FEATURES_STORAGE_KEY = 'experimentalFeatures'

const experimentalFeaturesChangeEvent = 'spacewave:experimental-features-change'

function readExperimentalFeaturesStorage(): boolean {
  if (typeof localStorage === 'undefined') return false
  try {
    return parseExperimentalFeaturesStorageValue(
      localStorage.getItem(EXPERIMENTAL_FEATURES_STORAGE_KEY),
    )
  } catch {
    return false
  }
}

function parseExperimentalFeaturesStorageValue(value: string | null): boolean {
  if (!value) return false
  switch (value.trim().toLowerCase()) {
    case '1':
    case 'true':
    case 'yes':
    case 'on':
      return true
    default:
      return false
  }
}

function notifyExperimentalFeaturesChanged(): void {
  if (typeof dispatchEvent !== 'function') return
  dispatchEvent(new Event(experimentalFeaturesChangeEvent))
}

function subscribeExperimentalFeaturesChanged(
  callback: () => void,
): () => void {
  if (typeof addEventListener !== 'function') return () => undefined

  const handleStorage = (storageEvent: StorageEvent) => {
    if (
      storageEvent.key &&
      storageEvent.key !== EXPERIMENTAL_FEATURES_STORAGE_KEY
    ) {
      return
    }
    callback()
  }
  addEventListener('storage', handleStorage)
  addEventListener(experimentalFeaturesChangeEvent, callback)
  return () => {
    removeEventListener('storage', handleStorage)
    removeEventListener(experimentalFeaturesChangeEvent, callback)
  }
}

// areExperimentalFeaturesEnabled returns true when the current browser should
// show experimental features.
export function areExperimentalFeaturesEnabled(
  isDev = !!import.meta.env?.DEV,
  preferenceEnabled = readExperimentalFeaturesStorage(),
): boolean {
  return isDev || preferenceEnabled
}

export function setExperimentalFeaturesEnabled(enabled: boolean): void {
  if (typeof localStorage === 'undefined') return
  try {
    if (enabled) {
      localStorage.setItem(EXPERIMENTAL_FEATURES_STORAGE_KEY, '1')
      return
    }
    localStorage.removeItem(EXPERIMENTAL_FEATURES_STORAGE_KEY)
  } finally {
    notifyExperimentalFeaturesChanged()
  }
}

export function useExperimentalFeaturesEnabled(
  isDev = !!import.meta.env?.DEV,
): boolean {
  return useSyncExternalStore(
    subscribeExperimentalFeaturesChanged,
    () => areExperimentalFeaturesEnabled(isDev),
    () => isDev,
  )
}

// isExperimentalCreatorVisible returns true when a creator should be shown for
// the current browser.
export function isExperimentalCreatorVisible(
  experimental: boolean | undefined,
  experimentalFeaturesEnabled = areExperimentalFeaturesEnabled(),
): boolean {
  return !(experimental ?? false) || experimentalFeaturesEnabled
}
