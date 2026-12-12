import { useStateNamespace } from '@s4wave/web/state/state.js'
import {
  useListState,
  type ListStateHandle,
} from '@s4wave/web/ui/list/index.js'

// useFileListState keeps a FileList's selection and sort in the file browser
// state namespace, sorted by name to start.
export function useFileListState(): ListStateHandle {
  const namespace = useStateNamespace(['file-browser'])
  return useListState(namespace, 'fileList', {
    sortKey: 'name',
    sortDirection: 'asc',
  })
}
