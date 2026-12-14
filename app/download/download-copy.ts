import type { DownloadEntry, DownloadOS } from './manifest.js'

// osHeadings are the section headings for each operating system.
export const osHeadings: Record<DownloadOS, string> = {
  macos: 'macOS',
  windows: 'Windows',
  linux: 'Linux',
}

// archHints say in plain words which computers a build is for, keyed by the
// manifest's os and arch, so an owner who doesn't know their chip can still
// choose.
const archHints: Record<string, string> = {
  'macos/arm64': 'For Macs with an M-series chip',
  'macos/amd64': 'For older Macs with an Intel chip',
  'windows/amd64': 'For most Windows PCs, with Intel or AMD chips',
  'windows/arm64': 'For Windows PCs with Snapdragon or other ARM chips',
  'linux/amd64': 'For most Linux PCs and servers, with Intel or AMD chips',
  'linux/arm64': 'For ARM computers, such as a 64-bit Raspberry Pi',
}

// archHint returns which computers an entry's build is for, or an empty
// string for a build without a hint.
export function archHint(entry: DownloadEntry): string {
  return archHints[`${entry.os}/${entry.arch}`] ?? ''
}

// primaryDownloadLabel names the main download press: what it downloads and
// for which computer, with an optional release such as v0.53.1. The
// command-line build says CLI, so it reads apart from the app's press.
export function primaryDownloadLabel(
  entry: DownloadEntry,
  releaseLabel?: string,
): string {
  const release = releaseLabel ? ` ${releaseLabel}` : ''
  const what = entry.kind === 'cli' ? ' CLI' : ''
  return `Download${release}${what} for ${entry.osLabel} (${entry.archLabel})`
}

// noDetectedBuild replaces the main download press when this device's
// system or chip isn't one Spacewave detects or builds for.
export const noDetectedBuild =
  "We couldn't tell which computer you're on. Choose a download below."

// downloadSubtitle is the subtitle under the download page title.
export function downloadSubtitle(cliOnly: boolean): string {
  return cliOnly
    ? 'The spacewave command for terminals on macOS, Windows, and Linux.'
    : 'Get the Spacewave app for macOS, Windows, and Linux.'
}

// cliIntro introduces the command-line tool.
export const cliIntro =
  'Run Spacewave from a terminal. Use it alongside the desktop app to automate tasks, run Spacewave on a server without a screen, or combine it with other command-line tools.'

// windowsNoticeLead says what Windows may show the first time an owner runs
// the installer.
export const windowsNoticeLead =
  'Windows may say it protected your PC the first time you run Spacewave. The app is signed, so you can check who published it and run it anyway.'
