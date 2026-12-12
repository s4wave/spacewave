import type { Resource } from '@aptre/bldr-sdk/hooks/useResource.js'
import { getObjectDisplayName } from '@s4wave/web/space/object-tree.js'
import type { LoadingView } from '@s4wave/web/ui/loading/types.js'

// WizardEnding is how a removed wizard ended, as the World records it:
// checking while the ending is read, unreadable when the read failed,
// finished as the object its Finish opens, or deleted, by a Cancel or a plain
// delete, or because the object it finished as was deleted since.
export type WizardEnding =
  | { status: 'checking' }
  | { status: 'unreadable'; error: string; retry: () => void }
  | { status: 'finished'; targetKey: string }
  | { status: 'deleted' }

// wizardEnding is the ending a watch of lookupWizardEnding shows.
export function wizardEnding(
  resource: Resource<string | undefined>,
): WizardEnding {
  if (resource.error) {
    return {
      status: 'unreadable',
      error: resource.error.message,
      retry: resource.retry,
    }
  }
  if (resource.loading) return { status: 'checking' }
  if (resource.value) return { status: 'finished', targetKey: resource.value }
  return { status: 'deleted' }
}

// wizardEndingView is the card each ending shows. Every ending offers a next
// step besides closing the tab: the finished object, or the Space.
export function wizardEndingView(
  ending: WizardEnding,
  actions: { open: (key: string) => void; openSpace: () => void },
): LoadingView {
  switch (ending.status) {
    case 'checking':
      return { state: 'loading', title: 'Checking how this wizard ended' }
    case 'unreadable':
      return {
        state: 'error',
        title: 'Could not check how this wizard ended',
        error: ending.error,
        onRetry: ending.retry,
      }
    case 'finished': {
      const name = getObjectDisplayName(ending.targetKey)
      return {
        state: 'synced',
        title: 'Wizard finished',
        detail: `It finished with ${name}.`,
        onRetry: () => actions.open(ending.targetKey),
        retryLabel: `Open ${name}`,
      }
    }
    case 'deleted':
      return {
        state: 'error',
        title: 'Wizard deleted',
        detail: 'This wizard no longer exists.',
        onRetry: actions.openSpace,
        retryLabel: 'Open Space',
      }
  }
}
