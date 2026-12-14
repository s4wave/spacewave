import { describe, expect, it } from 'vitest'

import {
  archHint,
  downloadSubtitle,
  primaryDownloadLabel,
} from './download-copy.js'
import { DOWNLOAD_MANIFEST } from './manifest.js'

describe('download copy', () => {
  it('gives every build in the manifest a plain hint', () => {
    for (const entry of DOWNLOAD_MANIFEST) {
      expect(archHint(entry)).not.toBe('')
    }
  })

  it('names the main download by system and chip without the file type', () => {
    const mac = DOWNLOAD_MANIFEST.find(
      (e) => e.kind === 'installer' && e.os === 'macos' && e.arch === 'arm64',
    )
    const cli = DOWNLOAD_MANIFEST.find(
      (e) => e.kind === 'cli' && e.os === 'linux' && e.arch === 'arm64',
    )
    if (!mac || !cli) throw new Error('manifest lacks the expected builds')
    expect(primaryDownloadLabel(mac)).toBe('Download for macOS (Apple Silicon)')
    expect(primaryDownloadLabel(mac, 'v0.53.1')).toBe(
      'Download v0.53.1 for macOS (Apple Silicon)',
    )
    expect(primaryDownloadLabel(cli)).toBe('Download CLI for Linux (ARM64)')
  })

  it('words the subtitle for the app and the command-line pages', () => {
    expect(downloadSubtitle(false)).toMatch(/Spacewave app/)
    expect(downloadSubtitle(true)).toMatch(/spacewave command/)
  })
})
