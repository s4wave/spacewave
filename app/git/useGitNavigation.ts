import { useCallback } from 'react'

import type { useHistory } from '@s4wave/web/router/history-router-context.js'
import type { FileEntry } from '@s4wave/web/editors/file-browser/types.js'

import {
  childPath,
  gitPath,
  parentPath,
  type RouteInfo,
  type ViewMode,
} from './layout/route.js'
import type { useGitBrowsingState } from './useGitBrowsingState.js'

// useGitNavigation encapsulates the shared toolbar navigation callbacks
// for git viewers: back, forward, up, ref select, mode change, path change,
// and file open. The hook takes route state, effectiveRef, and an optional
// workdir path for dual-mode worktree browsing. navigate is useGitNavigate's,
// so every route stays inside the viewer.
export function useGitNavigation(opts: {
  route: RouteInfo
  effectiveRef: string | null
  displayPath: string
  navigate: (path: string) => void
  history: ReturnType<typeof useHistory>
  workdirPath?: string
  onPendingName?: (entryId: string | null) => void
}) {
  const {
    route,
    effectiveRef,
    displayPath,
    navigate,
    history,
    workdirPath,
    onPendingName,
  } = opts
  const inWorkdir = route.mode === 'workdir' && workdirPath !== undefined

  const handleBack = useCallback(() => {
    onPendingName?.(null)
    history?.goBack()
  }, [history, onPendingName])

  const handleForward = useCallback(() => {
    onPendingName?.(null)
    history?.goForward()
  }, [history, onPendingName])

  const handleUp = useCallback(() => {
    if (inWorkdir) {
      if (workdirPath === '/') return
      onPendingName?.(null)
      navigate(gitPath.workdir(parentPath(workdirPath)))
      return
    }
    if (displayPath === '/' || !effectiveRef) return
    onPendingName?.(null)
    navigate(gitPath.tree(effectiveRef, parentPath(displayPath)))
  }, [
    inWorkdir,
    workdirPath,
    displayPath,
    effectiveRef,
    navigate,
    onPendingName,
  ])

  const handlePathChange = useCallback(
    (newPath: string) => {
      if (route.mode === 'workdir') {
        onPendingName?.(null)
        navigate(gitPath.workdir(newPath))
        return
      }
      if (!effectiveRef) return
      onPendingName?.(null)
      navigate(gitPath.tree(effectiveRef, newPath))
    },
    [route.mode, effectiveRef, navigate, onPendingName],
  )

  const handleOpen = useCallback(
    (entries: FileEntry[]) => {
      if (!entries.length) return
      const entry = entries[0]

      if (inWorkdir) {
        onPendingName?.(entry.id)
        navigate(gitPath.workdir(childPath(workdirPath, entry.name)))
        return
      }

      if (!effectiveRef) return
      onPendingName?.(entry.id)
      navigate(gitPath.tree(effectiveRef, childPath(displayPath, entry.name)))
    },
    [
      inWorkdir,
      effectiveRef,
      displayPath,
      workdirPath,
      navigate,
      onPendingName,
    ],
  )

  const handleRefSelect = useCallback(
    (refName: string) => {
      onPendingName?.(null)
      if (route.mode === 'log') {
        navigate(gitPath.commits(refName, route.logPath))
      } else if (route.mode === 'readme') {
        navigate(gitPath.readme(refName))
      } else {
        navigate(gitPath.tree(refName))
      }
    },
    [route.mode, route.logPath, navigate, onPendingName],
  )

  // The history of an open file or directory is its own, and Files returns to
  // it from there.
  const handleModeChange = useCallback(
    (mode: ViewMode) => {
      const ref = effectiveRef
      onPendingName?.(null)
      switch (mode) {
        case 'files':
          navigate(ref ? gitPath.tree(ref, route.logPath) : gitPath.root())
          return
        case 'readme':
          navigate(ref ? gitPath.readme(ref) : gitPath.root())
          return
        case 'log':
          navigate(
            ref
              ? gitPath.commits(ref, route.logPath ?? route.subpath)
              : gitPath.root(),
          )
          return
        case 'workdir':
          navigate(gitPath.workdir())
          return
        case 'changes':
          navigate(gitPath.changes())
          return
        case 'commit':
          return
      }
    },
    [effectiveRef, route.logPath, route.subpath, navigate, onPendingName],
  )

  // openCommit opens one commit's detail view.
  const openCommit = useCallback(
    (hash: string) => navigate(gitPath.commit(hash)),
    [navigate],
  )

  // openLog opens the whole branch's history.
  const openLog = useCallback(() => {
    if (effectiveRef) navigate(gitPath.commits(effectiveRef))
  }, [effectiveRef, navigate])

  return {
    handleBack,
    handleForward,
    handleUp,
    handlePathChange,
    handleOpen,
    handleRefSelect,
    handleModeChange,
    openCommit,
    openLog,
  }
}

// refBarPropsFor builds the selected ref bar's props: the tip commit, its
// retry, and its links to the commit, tree, and log views.
export function refBarPropsFor(
  tipCommitResource: ReturnType<
    typeof useGitBrowsingState
  >['tipCommitResource'],
  effectiveRef: string | null,
  navigate: (path: string) => void,
) {
  const tipCommit = tipCommitResource.value
  const tipCommitHash = tipCommit?.hash ?? null
  return {
    lastCommit: tipCommit ?? undefined,
    loading: tipCommitResource.loading,
    error: tipCommitResource.error,
    onRetry: tipCommitResource.retry,
    onClickCommit: tipCommitHash
      ? () => navigate(gitPath.commit(tipCommitHash))
      : undefined,
    onClickTree: effectiveRef
      ? () => navigate(gitPath.tree(effectiveRef))
      : undefined,
    onClickLog: effectiveRef
      ? () => navigate(gitPath.commits(effectiveRef))
      : undefined,
  }
}
