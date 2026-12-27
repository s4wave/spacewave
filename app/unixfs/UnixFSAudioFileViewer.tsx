import {
  type CSSProperties,
  type SyntheticEvent,
  useCallback,
  useRef,
  useState,
} from 'react'
import { LuDownload, LuMusic } from 'react-icons/lu'
import { createPlayer } from '@videojs/react'
import { Audio, audioFeatures, AudioSkin } from '@videojs/react/audio'
import '@videojs/react/audio/skin.css'

import { ViewerStatus } from '@s4wave/web/object/ViewerStatus.js'
import { cn } from '@s4wave/web/style/utils.js'
import { buttonVariants } from '@s4wave/web/ui/button.js'
import { LoadingInline } from '@s4wave/web/ui/loading/LoadingInline.js'

import { UnixFSOfflineNote } from './UnixFSOfflineNote.js'

// UnixFSAudioFileViewerProps are the props passed to the UnixFSAudioFileViewer.
export interface UnixFSAudioFileViewerProps {
  // title is the accessible label for the media element.
  title: string
  // inlineFileURL is the projected raw file URL used for playback.
  inlineFileURL: string
}

const Player = createPlayer({
  displayName: 'UnixFSAudioFileViewer',
  features: audioFeatures,
})

const mediaErrDecode = 3
const mediaErrSrcNotSupported = 4

// AudioPreviewState is what the player shows: loading until its metadata
// arrives, ready (buffering while a seek or stall waits for data), or failed
// with what went wrong and whether loading again can succeed.
type AudioPreviewState =
  | { status: 'loading' }
  | { status: 'ready'; buffering: boolean }
  | { status: 'failed'; message: string; retryable: boolean }

const loadingState: AudioPreviewState = { status: 'loading' }

const audioSkinStyle: CSSProperties = {
  '--media-border-radius': '0px',
}

// audioFailure says what a media error means for the person. A file this
// browser cannot decode or play fails the same way on every load, so the
// failure points at Download. A stopped load can succeed when loaded again.
function audioFailure(error: MediaError | null): AudioPreviewState {
  if (error?.code === mediaErrSrcNotSupported) {
    return {
      status: 'failed',
      message:
        'This browser can’t play this audio format. Download it to open it elsewhere.',
      retryable: false,
    }
  }
  if (error?.code === mediaErrDecode) {
    return {
      status: 'failed',
      message:
        'This browser can’t decode this audio file. Download it to open it elsewhere.',
      retryable: false,
    }
  }
  return {
    status: 'failed',
    message: 'The browser stopped loading the audio.',
    retryable: true,
  }
}

function UnixFSAudioPlayerSurface({
  title,
  inlineFileURL,
}: UnixFSAudioFileViewerProps) {
  const mediaRef = useRef<HTMLAudioElement | null>(null)
  const [state, setState] = useState<AudioPreviewState>(loadingState)

  // handleReady marks the audio ready once its metadata or data arrives.
  const handleReady = useCallback(() => {
    setState((prev) =>
      prev.status === 'ready' && !prev.buffering
        ? prev
        : { status: 'ready', buffering: false },
    )
  }, [])

  // handleBuffering marks ready audio waiting for data. Before the metadata
  // arrives the loading state already says so.
  const handleBuffering = useCallback(() => {
    setState((prev) =>
      prev.status === 'ready' && !prev.buffering
        ? { status: 'ready', buffering: true }
        : prev,
    )
  }, [])

  // handleError shows what the element's error means.
  const handleError = useCallback((event: SyntheticEvent<HTMLAudioElement>) => {
    setState(audioFailure(event.currentTarget.error))
  }, [])

  // handleRetry loads the source again, which fires the metadata or another
  // error, as the first load does.
  const handleRetry = useCallback(() => {
    setState(loadingState)
    mediaRef.current?.load()
  }, [])

  return (
    <div className="flex min-h-0 flex-1 flex-col overflow-hidden">
      {state.status === 'loading' && (
        <ViewerStatus state="waiting" what="the audio" rows={0} />
      )}
      {state.status === 'failed' && (
        <ViewerStatus
          state="failed"
          message={state.message}
          retry={state.retryable ? handleRetry : undefined}
        />
      )}
      {state.status === 'failed' && state.retryable && <UnixFSOfflineNote />}
      <div className="flex min-h-0 flex-1 overflow-auto p-4">
        <div className="border-foreground/6 bg-background-card/30 m-auto w-full max-w-2xl overflow-hidden rounded-lg border">
          <AudioHeader
            title={title}
            url={inlineFileURL}
            buffering={state.status === 'ready' && state.buffering}
          />
          <div
            className={cn(
              'border-foreground/8 border-t px-3.5 py-2',
              state.status === 'failed' && 'hidden',
            )}
          >
            <Player.Player>
              <AudioSkin
                className="flex min-h-0 w-full items-center rounded-none"
                style={audioSkinStyle}
              >
                <Audio
                  aria-label={title}
                  className="w-full"
                  data-testid="unixfs-audio-element"
                  onCanPlay={handleReady}
                  onError={handleError}
                  onLoadedMetadata={handleReady}
                  onPlaying={handleReady}
                  onSeeked={handleReady}
                  onSeeking={handleBuffering}
                  onWaiting={handleBuffering}
                  preload="metadata"
                  ref={mediaRef}
                  src={inlineFileURL}
                />
              </AudioSkin>
            </Player.Player>
          </div>
        </div>
      </div>
    </div>
  )
}

// AudioHeader names the audio over its player, says when it waits for data,
// and offers the download.
function AudioHeader({
  title,
  url,
  buffering,
}: {
  title: string
  url: string
  buffering: boolean
}) {
  return (
    <div className="flex items-center gap-3 px-3.5 py-3">
      <span
        aria-hidden
        className="bg-foreground/5 text-foreground-alt/70 flex size-8 shrink-0 items-center justify-center rounded-md"
      >
        <LuMusic className="size-4" />
      </span>
      <h3
        className="text-foreground min-w-0 flex-1 truncate text-xs font-medium"
        title={title}
      >
        {title}
      </h3>
      {buffering && <LoadingInline label="Buffering" tone="subtle" />}
      <a
        href={url}
        download={title}
        className={buttonVariants({ variant: 'outline', size: 'xs' })}
      >
        <LuDownload aria-hidden className="size-3.5" />
        Download
      </a>
    </div>
  )
}

// UnixFSAudioFileViewer renders a dedicated inline preview surface for audio
// files: the player in a card, with its waiting or failed state in a row above.
export function UnixFSAudioFileViewer(props: UnixFSAudioFileViewerProps) {
  return <UnixFSAudioPlayerSurface key={props.inlineFileURL} {...props} />
}
