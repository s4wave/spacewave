// @vitest-environment node
import { expect, it } from 'vitest'
import {
  mkdir,
  mkdtemp,
  rename,
  rm,
  symlink,
  writeFile,
} from 'node:fs/promises'
import { dirname, join, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'

import { ignoredSourcePath } from './development.js'
import { SourceWatcher, type SourceEvent } from './source-watcher.js'

const repoRoot = resolve(
  dirname(fileURLToPath(import.meta.url)),
  '../../../../',
)

it('ignores state, scratch, vendor and dependency trees but not similar names', () => {
  for (const path of [
    '.bldr',
    '.bldr-dist/web/index.ts',
    '/repo/.tmp/frontend/App.tsx',
    'vendor/github.com/x/y.go',
    'C:\\repo\\vendor\\x.ts',
    'node_modules/react/index.js',
    '.git/HEAD',
    'test-results/a.png',
  ]) {
    expect(ignoredSourcePath(path), path).toBe(true)
  }
  for (const path of [
    'app/vendor.ts',
    'web/vendored/x.ts',
    '.tmpl/x.ts',
    'web/bldr/index.ts',
    '.github/workflows/ci.yml',
  ]) {
    expect(ignoredSourcePath(path), path).toBe(false)
  }
})

it('reports adds, changes and removals under the root and nothing ignored', async () => {
  // The root sits under .tmp: the filter sees root-relative paths only.
  await mkdir(join(repoRoot, '.tmp'), { recursive: true })
  const root = await mkdtemp(join(repoRoot, '.tmp', 'source-watcher-'))
  const events: [SourceEvent, string][] = []
  const errors: Error[] = []
  let notify = () => {}
  const watcher = new SourceWatcher(
    root,
    ignoredSourcePath,
    (event, path) => {
      events.push([event, path.slice(root.length + 1)])
      notify()
    },
    (error) => errors.push(error),
  )
  // next waits until the expected event arrives, failing after two seconds,
  // then lets the directory settle: Bun drops a read that starts within a few
  // milliseconds of the one before (see SourceWatcher).
  const next = async (want: [SourceEvent, string]) => {
    const deadline = Date.now() + 2000
    while (!events.some(([e, p]) => e === want[0] && p === want[1])) {
      if (Date.now() > deadline)
        throw new Error(`missing ${want.join(' ')}: ${JSON.stringify(events)}`)
      await new Promise<void>((resolve) => {
        notify = resolve
        setTimeout(resolve, 50)
      })
    }
    await new Promise((resolve) => setTimeout(resolve, 50))
  }
  try {
    await mkdir(join(root, 'app'))
    await mkdir(join(root, 'node_modules', 'dep'), { recursive: true })
    await writeFile(join(root, 'app', 'App.tsx'), 'one')
    await symlink(root, join(root, 'loop'))
    await watcher.start()
    expect(events).toEqual([])

    // A write that moves the mtime is a change; a new file is an add.
    await writeFile(join(root, 'app', 'App.tsx'), 'two')
    await next(['change', 'app/App.tsx'])
    await writeFile(join(root, 'app', 'New.tsx'), 'new')
    await next(['add', 'app/New.tsx'])

    // An editor's atomic save replaces a known name: a change, not an add.
    events.length = 0
    await writeFile(join(root, 'app', '.App.tsx.swp'), 'three')
    await rename(
      join(root, 'app', '.App.tsx.swp'),
      join(root, 'app', 'App.tsx'),
    )
    await next(['change', 'app/App.tsx'])
    expect(
      events.filter(([e, p]) => e === 'add' && p === 'app/App.tsx'),
    ).toEqual([])

    // A new directory is walked and watched; its files are adds.
    await mkdir(join(root, 'web', 'ui'), { recursive: true })
    await writeFile(join(root, 'web', 'ui', 'Button.tsx'), 'b')
    await next(['add', 'web/ui/Button.tsx'])
    await writeFile(join(root, 'web', 'ui', 'Button.tsx'), 'bb')
    await next(['change', 'web/ui/Button.tsx'])

    // Removing a directory unlinks every file beneath it.
    await rm(join(root, 'web'), { recursive: true })
    await next(['unlink', 'web/ui/Button.tsx'])
    await rm(join(root, 'app', 'New.tsx'))
    await next(['unlink', 'app/New.tsx'])

    // Ignored trees report nothing.
    await writeFile(join(root, 'node_modules', 'dep', 'index.js'), 'x')
    await writeFile(join(root, 'app', 'last.ts'), 'x')
    await next(['add', 'app/last.ts'])
    await watcher.idle()
    expect(events.filter(([, p]) => p.startsWith('node_modules'))).toEqual([])
    expect(events.filter(([, p]) => p.startsWith('loop/'))).toEqual([])
    expect(errors).toEqual([])
  } finally {
    watcher.close()
    await rm(root, { recursive: true, force: true })
  }
})
