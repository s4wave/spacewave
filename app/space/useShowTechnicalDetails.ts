import { useStateAtom } from '@s4wave/web/state/state.js'

// useShowTechnicalDetails reads and sets the app-wide technical details
// choice: whether settings show peer IDs, transport errors and protocol terms
// beside their plain wording.
export function useShowTechnicalDetails(): [boolean, (show: boolean) => void] {
  return useStateAtom<boolean>(null, 'showTechnicalDetails', false)
}
