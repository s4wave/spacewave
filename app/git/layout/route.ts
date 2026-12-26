import { useCallback } from 'react'

import { localNavigation } from '@s4wave/web/router/history-router-context.js'
import { useNavigate } from '@s4wave/web/router/router-context.js'

// ViewMode controls which content panel is displayed.
export type ViewMode =
  | 'files'
  | 'readme'
  | 'log'
  | 'commit'
  | 'workdir'
  | 'changes'

// RouteInfo describes the parsed viewer route.
export interface RouteInfo {
  mode: ViewMode
  ref: string | null
  subpath: string
  commitHash: string | null
  // line is the 1-based line a file route selects with a #L<n> suffix, as
  // GitHub does, so a link can open a file at one line.
  line?: number
  // logPath is the file or directory whose history a log route shows. A log
  // route without one shows the whole branch.
  logPath?: string
}

// lineSuffix matches a file route's #L<n> line anchor.
const lineSuffix = /#L([1-9][0-9]*)$/

// refSegment spells a ref as one path segment, so a branch such as
// origin/holiday does not read as the branch origin and the folder holiday. A
// colon stands in for each slash: Git allows no colon in a ref name, and the
// router decodes percent escapes before this viewer reads the path.
function refSegment(ref: string): string {
  return ref.replaceAll('/', ':')
}

// segmentRef reads back the ref refSegment spelled.
function segmentRef(segment: string): string {
  return segment.replaceAll(':', '/')
}

// parseViewerRoute parses a GitHub-style viewer path into route components.
export function parseViewerRoute(viewerPath: string): RouteInfo {
  const segments = viewerPath.replace(/^\//, '').split('/').filter(Boolean)
  if (segments.length === 0) {
    return { mode: 'files', ref: null, subpath: '/', commitHash: null }
  }
  const action = segments[0]
  if ((action === 'tree' || action === 'blob') && segments.length >= 2) {
    const joined = segments.slice(2).join('/')
    const anchor = lineSuffix.exec(joined)
    const sub = anchor ? joined.slice(0, anchor.index) : joined
    return {
      mode: 'files',
      ref: segmentRef(segments[1]),
      subpath: sub ? '/' + sub : '/',
      commitHash: null,
      ...(anchor && { line: Number(anchor[1]) }),
    }
  }
  if (action === 'readme' && segments.length >= 2) {
    return {
      mode: 'readme',
      ref: segmentRef(segments[1]),
      subpath: '/',
      commitHash: null,
    }
  }
  if (action === 'commits' && segments.length >= 2) {
    return {
      mode: 'log',
      ref: segmentRef(segments[1]),
      subpath: '/',
      commitHash: null,
      ...(segments.length > 2 && { logPath: segments.slice(2).join('/') }),
    }
  }
  if (action === 'commit' && segments.length >= 2) {
    return {
      mode: 'commit',
      ref: segments[1],
      subpath: '/',
      commitHash: segments[1],
    }
  }
  if (action === 'workdir') {
    const sub = segments.slice(1).join('/')
    return {
      mode: 'workdir',
      ref: null,
      subpath: sub ? '/' + sub : '/',
      commitHash: null,
    }
  }
  if (action === 'changes') {
    return { mode: 'changes', ref: null, subpath: '/', commitHash: null }
  }
  return { mode: 'files', ref: null, subpath: '/', commitHash: null }
}

// gitPath builds the viewer-local paths parseViewerRoute reads back. Every Git
// viewer route goes through these builders, so a path and its parser change
// together.
export const gitPath = {
  // tree is a ref's tree at subpath, or the ref's root for an empty or '/'
  // subpath.
  tree(ref: string, subpath?: string): string {
    const clean = trimSlash(subpath)
    const root = '/tree/' + refSegment(ref)
    return clean ? root + '/' + clean : root
  },
  readme(ref: string): string {
    return '/readme/' + refSegment(ref)
  },
  // commits is a ref's history, or that of one file or directory in it.
  commits(ref: string, path?: string): string {
    const clean = trimSlash(path)
    const root = '/commits/' + refSegment(ref)
    return clean ? root + '/' + clean : root
  },
  commit(hash: string): string {
    return '/commit/' + hash
  },
  // workdir is the working directory at subpath, or its root.
  workdir(subpath?: string): string {
    const clean = trimSlash(subpath)
    return clean ? '/workdir/' + clean : '/workdir'
  },
  changes(): string {
    return '/changes'
  },
  // root is the viewer's default route: the head ref's files.
  root(): string {
    return '/'
  },
}

// trimSlash strips the leading slash of a subpath, mapping '/' to ''.
function trimSlash(subpath: string | undefined): string {
  if (!subpath || subpath === '/') return ''
  return subpath.replace(/^\//, '')
}

// childPath joins an entry name onto a viewer subpath without a leading slash.
export function childPath(subpath: string, name: string): string {
  const parent = trimSlash(subpath)
  return parent ? parent + '/' + name : name
}

// parentPath returns the parent of a viewer subpath, '/' at the root.
export function parentPath(subpath: string): string {
  return subpath.replace(/\/[^/]+\/?$/, '') || '/'
}

// useGitNavigate returns the Git viewers' only navigate: it opens a viewer
// path from gitPath inside this viewer. A bare absolute path would leave the
// viewer, since its host sends unmarked absolute paths to the app router
// (SpaceObjectContainer), so every path is marked local here.
export function useGitNavigate(): (path: string) => void {
  const navigate = useNavigate()
  return useCallback(
    (path: string) => navigate(localNavigation({ path })),
    [navigate],
  )
}
