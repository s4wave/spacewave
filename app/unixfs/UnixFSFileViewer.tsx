import { useCallback, useMemo, useState, type ReactNode } from 'react'
import {
  LuArrowRight,
  LuDownload,
  LuFile,
  LuFileText,
  LuImage,
  LuLink,
  LuRefreshCw,
  LuMusic,
  LuScan,
  LuVideo,
} from 'react-icons/lu'
import type { Resource } from '@aptre/bldr-sdk/hooks/useResource.js'
import { useResource } from '@aptre/bldr-sdk/hooks/useResource.js'
import type { StatResult } from '@s4wave/web/hooks/useUnixFSHandle.js'
import {
  isTextMimeType,
  isImageMimeType,
  isAudioMimeType,
  isVideoMimeType,
  useUnixFSHandle,
} from '@s4wave/web/hooks/useUnixFSHandle.js'
import type { FSHandle } from '@s4wave/sdk/unixfs/handle.js'
import { getUnixFSFileInfoKind } from '@s4wave/sdk/unixfs/file-kind.js'
import { useNavigate } from '@s4wave/web/router/router-context.js'
import { SpaceContainerContext } from '@s4wave/web/contexts/space-container-context.js'
import {
  localNavigation,
  useHistory,
} from '@s4wave/web/router/history-router-context.js'
import { Toolbar } from '@s4wave/web/editors/file-browser/Toolbar.js'
import {
  ViewerFloat,
  ViewerFloatLink,
  ViewerFloatPress,
  ViewerStage,
} from '@s4wave/web/object/ViewerFloat.js'
import { ViewerStatus } from '@s4wave/web/object/ViewerStatus.js'
import { cn } from '@s4wave/web/style/utils.js'
import { buttonVariants } from '@s4wave/web/ui/button.js'
import { CardButton } from '@s4wave/web/ui/CardButton.js'
import { LoadingInline } from '@s4wave/web/ui/loading/LoadingInline.js'
import { FileNoticeCard } from './FileNoticeCard.js'
import { UnixFSOfflineNote } from './UnixFSOfflineNote.js'
import { UnixFSAudioFileViewer } from './UnixFSAudioFileViewer.js'
import { UnixFSPdfFileViewer } from './UnixFSPdfFileViewer.js'
import { UnixFSVideoFileViewer } from './UnixFSVideoFileViewer.js'
import { UnixFSTextFileViewer } from './UnixFSTextFileViewer.js'

// UnixFSFileViewerProps are the props passed to the UnixFSFileViewer component.
export interface UnixFSFileViewerProps {
  // path is the file path being viewed.
  path: string
  // stat contains the file stat result with mime type.
  stat: StatResult
  // rootHandle is the root FSHandle resource for reading file content.
  rootHandle: Resource<FSHandle>
  // objectKey identifies the World object holding the file, such as the
  // UnixFS object, and the tree within that object when one object holds
  // several trees, such as a Git worktree's working directory and its commits.
  objectKey: string
  // hideToolbar suppresses the built-in toolbar when an outer component
  // (e.g. GitToolbar) already provides navigation.
  hideToolbar?: boolean
  // navigationActions lets a supplied root add a way back from the file.
  navigationActions?: ReactNode
  // footer is drawn under the file at every size, such as the references
  // strip of a file that is its own World object.
  footer?: ReactNode
  // inlineFileURL is the projected raw file URL for inline previews.
  inlineFileURL?: string
  // readOnly says why the file cannot be written, such as a commit's files.
  // The text viewer then offers no Edit.
  readOnly?: string
  // line is the 1-based line a text file scrolls to and highlights.
  line?: number
}

// FileIcon returns the appropriate icon for a mime type.
function FileIcon({
  mimeType,
  className,
}: {
  mimeType: string
  className?: string
}) {
  const cls = className ?? 'text-foreground-alt size-4'

  if (isTextMimeType(mimeType)) {
    return <LuFileText className={cls} />
  }
  if (isImageMimeType(mimeType)) {
    return <LuImage className={cls} />
  }
  if (isAudioMimeType(mimeType)) {
    return <LuMusic className={cls} />
  }
  if (isVideoMimeType(mimeType)) {
    return <LuVideo className={cls} />
  }
  return <LuFile className={cls} />
}

// BinaryFileViewer stands in for a file without a preview, and offers its
// download where the file has an address.
function BinaryFileViewer({
  mimeType,
  name,
  url,
}: {
  mimeType: string
  name: string
  url?: string
}) {
  return (
    <FileNoticeCard
      icon={<FileIcon mimeType={mimeType} className="size-4" />}
      title="Preview not available"
      action={
        url && (
          <a
            href={url}
            download={name}
            className={buttonVariants({ variant: 'outline', size: 'xs' })}
          >
            <LuDownload aria-hidden className="size-3.5" />
            Download
          </a>
        )
      }
    >
      <p>
        Spacewave can’t show this kind of file.
        {url && ' Download it to open it in another app.'}
      </p>
      <p className="font-mono break-all">{mimeType}</p>
    </FileNoticeCard>
  )
}

// ImageLoad is one load of an image: the address read, the attempt (a Retry
// mounts a fresh img), and whether the browser failed to load or decode it.
interface ImageLoad {
  url?: string
  attempt: number
  failed: boolean
}

// freshImage is the first load of an address.
function freshImage(url?: string): ImageLoad {
  return { url, attempt: 0, failed: false }
}

// ImageFileViewer fills the pane with the image, fitted to the pane or at the
// image's own size, with the size press and Download floating over the image.
function ImageFileViewer({
  alt,
  inlineFileURL,
}: {
  alt: string
  inlineFileURL?: string
}) {
  // actual draws the image at its own size rather than fitted to the pane.
  const [actual, setActual] = useState(false)

  // image is the load the img shows: its address, its attempt, and whether
  // it failed. Another address starts a fresh load, so an image that failed
  // before loads again when the person comes back to it.
  const [image, setImage] = useState<ImageLoad>(() => freshImage(inlineFileURL))
  if (image.url !== inlineFileURL) {
    setImage(freshImage(inlineFileURL))
  }
  const failed = image.url === inlineFileURL && image.failed

  // handleError fails the load of the address the img still shows.
  const handleError = useCallback(() => {
    setImage((prev) =>
      prev.url === inlineFileURL ? { ...prev, failed: true } : prev,
    )
  }, [inlineFileURL])

  // handleRetry mounts a fresh img, which reads the image again. The browser
  // does not say whether the read or the decode failed, so Retry shows for
  // both. A decode failure fails again and still offers Download.
  const handleRetry = useCallback(() => {
    setImage((prev) => ({ ...prev, attempt: prev.attempt + 1, failed: false }))
  }, [])

  return (
    <>
      {failed && (
        <ViewerStatus
          state="failed"
          message="Could not show the image: this browser could not load or decode it. Download it to open it elsewhere."
          retry={handleRetry}
        />
      )}
      {failed && <UnixFSOfflineNote />}
      <ViewerStage media={failed ? 'failed' : 'still'}>
        <div
          className={cn(
            'flex min-h-0 flex-1 overflow-auto',
            !actual && 'items-center justify-center p-4',
          )}
        >
          {!failed && (
            <img
              key={image.attempt}
              alt={alt}
              className={cn(
                'shrink-0',
                actual
                  ? 'm-auto max-w-none'
                  : 'max-h-full max-w-full object-contain',
              )}
              src={inlineFileURL}
              onError={handleError}
            />
          )}
        </div>
        <ViewerFloat at="tr" label="Image">
          {!failed && (
            <ViewerFloatPress
              label="Actual size"
              icon={<LuScan aria-hidden />}
              aria-pressed={actual}
              onClick={() => setActual((v) => !v)}
            />
          )}
          {inlineFileURL && (
            <ViewerFloatLink
              label="Download"
              icon={<LuDownload aria-hidden />}
              essential
              href={inlineFileURL}
              download={alt}
            />
          )}
        </ViewerFloat>
      </ViewerStage>
    </>
  )
}

// SymlinkViewer shows where a link goes, with a press that goes there.
function SymlinkViewer({
  target,
  loading,
  failed,
  onNavigate,
  onRetry,
}: {
  target: string
  loading: boolean
  failed: boolean
  onNavigate?: () => void
  onRetry?: () => void
}) {
  return (
    <>
      {(loading || failed) && <UnixFSOfflineNote />}
      <FileNoticeCard
        icon={<LuLink />}
        title="Symbolic link"
        action={
          !loading && failed && onRetry ? (
            <CardButton
              rank="primary"
              label="Retry"
              className="pointer-coarse:h-11"
              icon={<LuRefreshCw aria-hidden className="size-3.5" />}
              onClick={onRetry}
            />
          ) : (
            !loading &&
            onNavigate && (
              <CardButton
                rank="primary"
                label="Go to target"
                className="pointer-coarse:h-11"
                icon={<LuArrowRight aria-hidden className="size-3.5" />}
                onClick={onNavigate}
              />
            )
          )
        }
      >
        <SymlinkTarget target={target} loading={loading} failed={failed} />
      </FileNoticeCard>
    </>
  )
}

// SymlinkTarget is the link's target, the wait for it, or that it could not be
// read.
function SymlinkTarget({
  target,
  loading,
  failed,
}: {
  target: string
  loading: boolean
  failed: boolean
}) {
  if (loading) return <LoadingInline label="Reading target" tone="subtle" />
  if (failed) {
    return (
      <p role="alert" className="text-destructive">
        Spacewave couldn’t read where this link goes.
      </p>
    )
  }
  return <p className="font-mono break-all">{target}</p>
}

/**
 * FileBodyKind is how the file content is shown. Media kinds contain their URL.
 */
type FileBodyKind =
  | { kind: 'symlink' | 'text' }
  | { kind: 'binary'; url?: string }
  | { kind: 'image' | 'pdf' | 'audio' | 'video'; url: string }

/** fileBodyKindFor picks how the file content is shown. */
function fileBodyKindFor(
  stat: StatResult,
  inlineFileURL: string | undefined,
): FileBodyKind {
  const fileKind = stat.fileKind ?? getUnixFSFileInfoKind(stat.info)
  if (fileKind === 'symlink') return { kind: 'symlink' }

  const { mimeType } = stat
  if (inlineFileURL) {
    if (isImageMimeType(mimeType)) return { kind: 'image', url: inlineFileURL }
    if (mimeType === 'application/pdf') {
      return { kind: 'pdf', url: inlineFileURL }
    }
    if (isAudioMimeType(mimeType)) return { kind: 'audio', url: inlineFileURL }
    if (isVideoMimeType(mimeType)) return { kind: 'video', url: inlineFileURL }
  }
  if (isTextMimeType(mimeType)) return { kind: 'text' }
  return { kind: 'binary', url: inlineFileURL }
}

/** baseName returns the last path segment, or the fallback for the root. */
function baseName(path: string, fallback: string): string {
  return path.split('/').filter(Boolean).at(-1) ?? fallback
}

/** resolveSymlinkTarget resolves a symlink target against its parent directory. */
function resolveSymlinkTarget(target: string, path: string): string {
  const parent = path.replace(/\/[^/]*$/, '') || '/'
  const parts = (
    target.startsWith('/') || parent === '/'
      ? []
      : parent.split('/').filter(Boolean)
  ).concat(target.split('/').filter(Boolean))
  const resolved: string[] = []
  for (const part of parts) {
    if (part === '..') {
      resolved.pop()
    } else if (part !== '.') {
      resolved.push(part)
    }
  }
  return '/' + resolved.join('/')
}

/** SymlinkBody reads the symlink target and navigates to it on request. */
function SymlinkBody({
  rootHandle,
  path,
}: {
  rootHandle: Resource<FSHandle>
  path: string
}) {
  const navigate = useNavigate()
  const symlinkHandle = useUnixFSHandle(rootHandle, path)
  const targetResource = useResource(
    symlinkHandle,
    (h: { readlink: () => Promise<string> }) => h.readlink(),
    [],
  )

  const target = targetResource.value
  const resolvedTarget = useMemo(
    () => (target ? resolveSymlinkTarget(target, path) : null),
    [target, path],
  )

  const handleNavigate = useCallback(() => {
    if (resolvedTarget) {
      navigate(localNavigation({ path: resolvedTarget }))
    }
  }, [resolvedTarget, navigate])

  return (
    <SymlinkViewer
      target={target ?? ''}
      loading={targetResource.loading}
      failed={!!targetResource.error}
      onNavigate={resolvedTarget ? handleNavigate : undefined}
      onRetry={targetResource.retry}
    />
  )
}

/** FileBody renders the file content for its kind. */
function FileBody({
  path,
  stat,
  rootHandle,
  body,
}: Pick<UnixFSFileViewerProps, 'path' | 'stat' | 'rootHandle'> & {
  body: Exclude<FileBodyKind, { kind: 'text' }>
}) {
  switch (body.kind) {
    case 'symlink':
      return <SymlinkBody rootHandle={rootHandle} path={path} />
    case 'image':
      return (
        <ImageFileViewer
          alt={baseName(path, 'image')}
          inlineFileURL={body.url}
        />
      )
    case 'pdf':
      return (
        <UnixFSPdfFileViewer
          title={baseName(path, 'pdf')}
          inlineFileURL={body.url}
        />
      )
    case 'audio':
      return (
        <UnixFSAudioFileViewer
          title={baseName(path, 'audio')}
          inlineFileURL={body.url}
        />
      )
    case 'video':
      return (
        <UnixFSVideoFileViewer
          title={baseName(path, 'video')}
          inlineFileURL={body.url}
        />
      )
    case 'binary':
      return (
        <BinaryFileViewer
          mimeType={stat.mimeType}
          name={baseName(path, 'file')}
          url={body.url}
        />
      )
  }
}

/**
 * FileToolbar renders the path toolbar with history and parent navigation,
 * and the shown file's presses in its actions slot.
 */
function FileToolbar({ path, actions }: { path: string; actions?: ReactNode }) {
  const navigate = useNavigate()
  const history = useHistory()

  const handleBack = useCallback(() => {
    history?.goBack()
  }, [history])

  const handleForward = useCallback(() => {
    history?.goForward()
  }, [history])

  const handleUp = useCallback(() => {
    navigate({ path: '../' })
  }, [navigate])

  const handlePathChange = useCallback(
    (newPath: string) => {
      navigate(localNavigation({ path: newPath }))
    },
    [navigate],
  )

  return (
    <Toolbar
      currentPath={path}
      onPathChange={handlePathChange}
      onNavigate={handlePathChange}
      onBack={handleBack}
      onForward={handleForward}
      onUp={handleUp}
      canGoBack={history?.canGoBack ?? false}
      canGoForward={history?.canGoForward ?? false}
      canGoUp={path !== '/'}
      actions={actions}
    />
  )
}

// UnixFSFileViewer displays file content.
export function UnixFSFileViewer({
  path,
  stat,
  rootHandle,
  objectKey,
  hideToolbar,
  navigationActions,
  footer,
  inlineFileURL,
  readOnly,
  line,
}: UnixFSFileViewerProps) {
  // A text file puts its presses in the navigator, the pane's one bar, or
  // draws its own bar where an outer component owns navigation. The key ends
  // the viewer and its draft when the Space, object or path changes, so a
  // draft never moves to another file. An unmount by a parent ends the draft
  // too.
  const spaceId = SpaceContainerContext.useContextSafe()?.spaceId
  const body = fileBodyKindFor(stat, inlineFileURL)
  if (body.kind === 'text') {
    const renderToolbar = (presses: ReactNode) => (
      <FileToolbar
        path={path}
        actions={
          <>
            {navigationActions}
            {presses}
          </>
        }
      />
    )
    return (
      <div
        data-testid="unixfs-browser"
        className="bg-file-back flex h-full w-full flex-col overflow-hidden"
      >
        <UnixFSTextFileViewer
          key={`${spaceId ?? ''}/${objectKey}/${path}`}
          rootHandle={rootHandle}
          path={path}
          readOnly={readOnly}
          line={line}
          description={stat.mimeType}
          renderBar={hideToolbar ? undefined : renderToolbar}
        />
        {footer}
      </div>
    )
  }

  return (
    <div
      data-testid="unixfs-browser"
      className="flex h-full w-full flex-col overflow-hidden"
    >
      {!hideToolbar && <FileToolbar path={path} actions={navigationActions} />}

      {/* File content */}
      <div className="bg-file-back flex min-h-0 flex-1 flex-col overflow-hidden">
        <FileBody path={path} stat={stat} rootHandle={rootHandle} body={body} />
      </div>
      {footer}
    </div>
  )
}
