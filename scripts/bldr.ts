import { spawn, spawnSync, type ChildProcess } from 'node:child_process'
import { existsSync } from 'node:fs'
import { homedir } from 'node:os'
import { join, resolve } from 'node:path'

// Go's build cache tracks source and dependency changes, including GoScript.
// A prebuilt binary can silently compile releases with an obsolete runtime.
const rawArgs = process.argv.slice(2)

function expandHome(value: string): string {
  if (value === '~') return homedir()
  if (value.startsWith('~/')) return join(homedir(), value.slice(2))
  return value
}

function findSpacewaveBin(): string {
  const candidates = [
    process.env.SPACEWAVE_BIN,
    resolve(process.cwd(), 'bin/spacewave'),
    join(homedir(), 'company/bin/spacewave'),
    'spacewave',
  ].filter((c): c is string => Boolean(c))
  for (const candidate of candidates) {
    if (candidate === 'spacewave' || existsSync(candidate)) {
      return candidate
    }
  }
  return 'spacewave'
}

function extractAttachFlag(args: string[]): {
  attachTarget: string | null
  rest: string[]
} {
  const rest: string[] = []
  let attachTarget: string | null = null
  for (let i = 0; i < args.length; i++) {
    const arg = args[i]
    if (arg === '--attach' && i + 1 < args.length) {
      attachTarget = args[++i]
      continue
    }
    if (arg.startsWith('--attach=')) {
      attachTarget = arg.slice('--attach='.length)
      continue
    }
    rest.push(arg)
  }
  return { attachTarget, rest }
}

async function openAttachedDaemonListener(statePath: string): Promise<{
  url: string
  child: ChildProcess
}> {
  const bin = findSpacewaveBin()
  const expanded = expandHome(statePath)
  const child = spawn(
    bin,
    ['web', '--full', '--state-path', expanded, '--print-url'],
    { stdio: ['ignore', 'pipe', 'inherit'] },
  )
  const url = await new Promise<string>((resolveUrl, rejectUrl) => {
    let buf = ''
    child.stdout?.setEncoding('utf8')
    child.stdout?.on('data', (chunk: string) => {
      buf += chunk
      const nl = buf.indexOf('\n')
      if (nl !== -1) {
        resolveUrl(buf.slice(0, nl).trim())
      }
    })
    child.once('error', rejectUrl)
    child.once('exit', (code) => {
      rejectUrl(
        new Error(
          `${bin} web --full --state-path ${expanded} exited (${code ?? 'signal'}) before printing a URL`,
        ),
      )
    })
  })
  return { url, child }
}

async function main() {
  const { attachTarget, rest } = extractAttachFlag(rawArgs)
  let attachedChild: ChildProcess | null = null
  const finalArgs = [...rest]

  if (attachTarget) {
    if (
      attachTarget.startsWith('http://') ||
      attachTarget.startsWith('https://')
    ) {
      finalArgs.push('--native', '--daemon-url', attachTarget)
    } else {
      const { url, child } = await openAttachedDaemonListener(attachTarget)
      attachedChild = child
      finalArgs.push('--native', '--daemon-url', url)
    }
  }

  const cleanup = () => {
    if (attachedChild && !attachedChild.killed) {
      attachedChild.kill('SIGTERM')
    }
  }
  process.on('SIGINT', cleanup)
  process.on('SIGTERM', cleanup)

  try {
    const result = spawnSync(
      'bun',
      [
        'run',
        'go:run',
        '--',
        'github.com/s4wave/spacewave/bldr/cmd/bldr',
        '--bldr-src-path=../..',
        ...finalArgs,
      ],
      { cwd: process.cwd(), stdio: 'inherit' },
    )
    if (result.status !== 0) {
      throw new Error(
        `go run bldr ${finalArgs.join(' ')} exited ${result.status}`,
      )
    }
  } finally {
    cleanup()
  }
}

main().catch((err) => {
  console.error(err instanceof Error ? err.message : String(err))
  process.exit(1)
})
