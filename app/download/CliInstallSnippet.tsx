import type { ReactNode } from 'react'

import { CopyButton } from '@s4wave/web/ui/CopyButton.js'

import type { DownloadEntry } from './manifest.js'

interface CliInstallSnippetProps {
  entry: DownloadEntry
}

// CliInstallSnippet renders the per-OS install instructions for a CLI
// archive entry. Linux targets get a curl + tar one-liner with a copy
// button. macOS and Windows targets get zip-extract steps.
export function CliInstallSnippet({ entry }: CliInstallSnippetProps) {
  if (entry.os === 'windows') {
    return <WindowsSnippet />
  }
  if (entry.os === 'macos') {
    return <MacOSSnippet />
  }
  return <UnixSnippet entry={entry} />
}

// UnixSnippet offers a command that downloads and unpacks the spacewave
// command in one step.
function UnixSnippet({ entry }: { entry: DownloadEntry }) {
  const command = `curl -fsSL ${entry.url} | tar -xz -C /usr/local/bin spacewave`
  return (
    <div className="flex min-w-0 flex-col gap-3">
      <p className="text-foreground-alt max-w-prose text-sm leading-relaxed">
        To install on {entry.osLabel} ({entry.archLabel}), paste this into a
        terminal. It puts the <Code>spacewave</Code> command in{' '}
        <Code>/usr/local/bin</Code>. If it says permission denied, add{' '}
        <Code>sudo</Code> before <Code>tar</Code>.
      </p>
      <CopyableCommand command={command} />
      <p className="text-foreground-alt max-w-prose text-sm leading-relaxed">
        Then run <Code>spacewave status</Code> to check it works.
      </p>
    </div>
  )
}

// MacOSSnippet lists the steps to install the command from its zip file.
function MacOSSnippet() {
  return (
    <div className="flex min-w-0 flex-col gap-3">
      <p className="text-foreground-alt max-w-prose text-sm leading-relaxed">
        On a Mac, the command comes in a zip file, signed and checked by Apple.
      </p>
      <ol className="text-foreground-alt ml-4 max-w-prose list-decimal space-y-1.5 text-sm leading-relaxed">
        <li>Download the zip for your Mac below and open it.</li>
        <li>
          Move <Code>spacewave</Code> to a folder your terminal looks in for
          commands, such as <Code>/usr/local/bin</Code>.
        </li>
        <li>
          Open a new terminal and run <Code>spacewave status</Code> to check it
          works.
        </li>
      </ol>
    </div>
  )
}

// WindowsSnippet lists the steps to install the command from its zip file.
function WindowsSnippet() {
  return (
    <div className="flex min-w-0 flex-col gap-3">
      <p className="text-foreground-alt max-w-prose text-sm leading-relaxed">
        On Windows, the command comes in a zip file. There&apos;s no installer
        for it yet.
      </p>
      <ol className="text-foreground-alt ml-4 max-w-prose list-decimal space-y-1.5 text-sm leading-relaxed">
        <li>Download the zip for your PC below and unzip it.</li>
        <li>
          Move <Code>spacewave.exe</Code> to a folder on your PATH, such as{' '}
          <Code>%USERPROFILE%\bin</Code> after adding that folder to PATH.
        </li>
        <li>
          Open a new terminal and run <Code>spacewave status</Code> to check it
          works.
        </li>
      </ol>
    </div>
  )
}

// Code sets a command, file or folder name in the snippet's text, kept on
// one line so a path never breaks at a slash.
function Code({ children }: { children: ReactNode }) {
  return <code className="font-mono whitespace-nowrap">{children}</code>
}

// CopyableCommand shows a command in full, wrapped across lines rather than
// clipped, with its copy press pinned to the first line.
function CopyableCommand({ command }: { command: string }) {
  return (
    <div className="border-foreground/10 bg-background/40 flex min-w-0 items-start gap-2 rounded-md border px-3 py-2">
      <code className="text-foreground min-w-0 flex-1 py-1 font-mono text-xs break-all whitespace-pre-wrap">
        {command}
      </code>
      <CopyButton text={command} label="Copy command" />
    </div>
  )
}
