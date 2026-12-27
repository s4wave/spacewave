import type { ComponentProps, ReactNode } from 'react'
import { cleanup, fireEvent, render, screen } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'

import { UnixFSAudioFileViewer } from './UnixFSAudioFileViewer.js'

vi.mock('@videojs/react', () => ({
  createPlayer: () => ({
    Player: ({ children }: { children?: ReactNode }) => children ?? null,
  }),
}))

vi.mock('@videojs/react/audio', () => ({
  Audio: (props: ComponentProps<'audio'>) => <audio {...props} />,
  audioFeatures: {},
  AudioSkin: ({
    children,
    ...props
  }: ComponentProps<'div'> & { children?: ReactNode }) => (
    <div {...props}>{children}</div>
  ),
}))

describe('UnixFSAudioFileViewer', () => {
  afterEach(() => {
    cleanup()
  })

  it('relies on the video.js chrome instead of native audio controls', () => {
    render(
      <UnixFSAudioFileViewer
        title="song.mp3"
        inlineFileURL="/p/spacewave-core/fs/u/1/so/space-test/-/docs/demo/-/nested/song.mp3?inline=1"
      />,
    )

    const audio = screen.getByTestId('unixfs-audio-element')
    expect(audio.hasAttribute('controls')).toBe(false)
    expect(screen.queryByText('Audio preview')).toBeNull()
  })

  it('shows a loading state until audio metadata is available', () => {
    render(
      <UnixFSAudioFileViewer
        title="song.mp3"
        inlineFileURL="/p/spacewave-core/fs/u/1/so/space-test/-/docs/demo/-/nested/song.mp3?inline=1"
      />,
    )

    expect(screen.getByText('Loading the audio')).toBeDefined()

    const audio = screen.getByTestId('unixfs-audio-element')
    fireEvent(audio, new Event('loadedmetadata'))

    expect(screen.queryByText('Loading the audio')).toBeNull()
  })

  it('shows an unsupported state when the browser rejects the audio source', () => {
    render(
      <UnixFSAudioFileViewer
        title="song.flac"
        inlineFileURL="/p/spacewave-core/fs/u/1/so/space-test/-/docs/demo/-/nested/song.flac?inline=1"
      />,
    )

    const audio = screen.getByTestId('unixfs-audio-element')
    Object.defineProperty(audio, 'error', {
      configurable: true,
      value: { code: 4 },
    })
    fireEvent(audio, new Event('error'))

    expect(screen.getByRole('alert').textContent).toBe(
      'This browser can’t play this audio format. Download it to open it elsewhere.',
    )
    expect(screen.queryByRole('button', { name: 'Retry' })).toBeNull()
    expect(
      screen.getByRole('link', { name: 'Download' }).getAttribute('download'),
    ).toBe('song.flac')
  })

  it('loads the audio again on Retry after the browser stops', () => {
    render(<UnixFSAudioFileViewer title="song.mp3" inlineFileURL="/song.mp3" />)
    const audio = screen.getByTestId('unixfs-audio-element')
    const load = vi.fn()
    Object.defineProperty(audio, 'load', { configurable: true, value: load })
    Object.defineProperty(audio, 'error', {
      configurable: true,
      value: { code: 2 },
    })
    fireEvent(audio, new Event('error'))

    fireEvent.click(screen.getByRole('button', { name: 'Retry' }))
    expect(load).toHaveBeenCalledOnce()
    expect(screen.getByText('Loading the audio')).toBeDefined()
  })

  it('resets player chrome when the projected file url changes', () => {
    const { rerender } = render(
      <UnixFSAudioFileViewer
        title="song.mp3"
        inlineFileURL="/p/spacewave-core/fs/u/1/so/space-test/-/docs/demo/-/nested/song.mp3?inline=1"
      />,
    )

    const firstAudio = screen.getByTestId('unixfs-audio-element')
    fireEvent(firstAudio, new Event('loadedmetadata'))
    expect(screen.queryByText('Loading the audio')).toBeNull()

    rerender(
      <UnixFSAudioFileViewer
        title="song.m4a"
        inlineFileURL="/p/spacewave-core/fs/u/1/so/space-test/-/docs/demo/-/nested/song.m4a?inline=1"
      />,
    )

    expect(screen.getByText('Loading the audio')).toBeDefined()
    const secondAudio = screen.getByTestId('unixfs-audio-element')
    expect(secondAudio.getAttribute('src')).toBe(
      '/p/spacewave-core/fs/u/1/so/space-test/-/docs/demo/-/nested/song.m4a?inline=1',
    )
  })
})
