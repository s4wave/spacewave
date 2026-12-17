import { watch, type FSWatcher, type Stats } from 'node:fs'
import { lstat, readdir } from 'node:fs/promises'
import { basename, dirname, isAbsolute, join, relative, sep } from 'node:path'

/** SourceEvent is one of the watcher events Vite's dev server consumes. */
export type SourceEvent = 'add' | 'change' | 'unlink'

/**
 * SourceWatcher reports edits under a project root as the add, change and
 * unlink events Vite's own watcher emits, so the frontend compiler can run
 * Vite with `server.watch: null` and own its watcher.
 *
 * Vite's chokidar watcher tests every path against every ignore pattern three
 * times during its initial walk, and Vite always adds three `**` globs. Under
 * Bun each glob test costs about 20 us, so over a 16.5k-path repository the
 * walk blocked the compiler's event loop for 2.8 s after bldr's own globs were
 * removed. This watcher tests each directory entry once with the caller's
 * function and watches directories, not files.
 *
 * Bun 1.3.4 on Linux drops every event of a directory read that begins
 * within a few milliseconds of the read before it: a file written 1 ms after
 * another event was lost in 5 of 8 runs, at 5 ms in 1 of 8, at 10 ms in none.
 * Vite's chokidar watcher sits on the same fs.watch and has the same gap.
 * Edits made by hand are seconds apart; a burst such as a branch switch can
 * lose events until the file changes again.
 *
 * Contract:
 * - Paths are absolute. `ignored` receives the path relative to the root, so
 *   a root that itself sits under an ignored name still watches its tree.
 * - The initial walk emits nothing. After it, a new file emits add, a removed
 *   file emits unlink, and a write that moves the file's inode, size or mtime
 *   emits change.
 *   Replacing a file by rename emits change, because the name stays known.
 * - Removing a directory emits unlink for every known file beneath it.
 * - Symbolic links are reported as files and never followed, so a link cycle
 *   cannot recurse.
 * - Events are handled one at a time in arrival order, so one path's lstat
 *   results cannot be applied out of order.
 */
export class SourceWatcher {
  // dirs maps each watched directory to its watcher and known entry names.
  private readonly dirs = new Map<
    string,
    { watcher: FSWatcher; files: Set<string> }
  >()
  // extra holds single files outside the root added through addFile.
  private readonly extra = new Map<string, FSWatcher>()
  // seen holds the last reported identity of each file that has changed:
  // inode, size and mtime. The inode catches a replacement written within
  // the filesystem's mtime granularity (about 4 ms on ext4).
  private readonly seen = new Map<string, string>()
  // queue serializes event handling.
  private queue: Promise<void> = Promise.resolve()
  private closed = false

  constructor(
    private readonly root: string,
    private readonly ignored: (relativePath: string) => boolean,
    private readonly emit: (event: SourceEvent, path: string) => void,
    private readonly onError: (error: Error) => void,
  ) {}

  /** start walks the root and resolves once every directory is watched. */
  public start(): Promise<void> {
    return this.enqueue(() => this.watchTree(this.root, false))
  }

  /** addFile watches one file outside the root, as Vite's watcher.add does. */
  public addFile(path: string): void {
    if (this.closed || this.inside(path) || this.extra.has(path)) return
    try {
      this.extra.set(
        path,
        watch(path, () => this.enqueue(() => this.updateExtra(path))),
      )
    } catch (error) {
      this.onError(error as Error)
    }
  }

  /** close stops every watcher. Events still queued are dropped. */
  public close(): void {
    this.closed = true
    for (const { watcher } of this.dirs.values()) watcher.close()
    for (const watcher of this.extra.values()) watcher.close()
    this.dirs.clear()
    this.extra.clear()
  }

  /** idle resolves after every event received so far has been handled. */
  public idle(): Promise<void> {
    return this.queue
  }

  private enqueue(task: () => Promise<void>): Promise<void> {
    this.queue = this.queue.then(task).catch((error: Error) => {
      if (!this.closed) this.onError(error)
    })
    return this.queue
  }

  private inside(path: string): boolean {
    const rel = relative(this.root, path)
    return rel !== '..' && !rel.startsWith('..' + sep) && !isAbsolute(rel)
  }

  private isIgnored(path: string): boolean {
    const rel = relative(this.root, path)
    return rel !== '' && this.ignored(rel)
  }

  // watchTree watches dir and each directory below it. With report set, every
  // file found is new and emits add.
  private async watchTree(dir: string, report: boolean): Promise<void> {
    if (this.closed || this.dirs.has(dir)) return
    let entries
    try {
      entries = await readdir(dir, { withFileTypes: true })
    } catch (error) {
      if ((error as NodeJS.ErrnoException).code === 'ENOENT') return
      throw error
    }
    let watcher: FSWatcher
    try {
      watcher = watch(dir, (_event, name) =>
        this.enqueue(() =>
          name ? this.update(join(dir, String(name))) : this.rescan(dir),
        ),
      )
    } catch (error) {
      // A directory that cannot be watched, such as one without read
      // permission or past the host's inotify limit, is reported and skipped.
      this.onError(error as Error)
      return
    }
    // Bun on Linux opens each entry of a watched directory, and a dangling
    // symbolic link among them errors the watch and ends its events. The
    // error names the directory whose own files then go unreported.
    watcher.on('error', (error) =>
      this.onError(new Error(`watch ${dir}: ${error.message}`)),
    )
    const files = new Set<string>()
    this.dirs.set(dir, { watcher, files })
    for (const entry of entries) {
      const path = join(dir, entry.name)
      if (this.isIgnored(path)) continue
      if (entry.isDirectory()) {
        await this.watchTree(path, report)
      } else if (entry.isFile() || entry.isSymbolicLink()) {
        files.add(entry.name)
        if (report) this.emit('add', path)
      }
    }
  }

  // update applies the current state of one path named by a directory event.
  private async update(path: string): Promise<void> {
    if (this.closed || this.isIgnored(path)) return
    const parent = this.dirs.get(dirname(path))
    if (!parent) return
    const name = basename(path)
    const stats = await lstat(path).catch(() => undefined)
    if (!stats) {
      if (this.dirs.has(path)) this.unwatchTree(path)
      else if (parent.files.delete(name)) {
        this.seen.delete(path)
        this.emit('unlink', path)
      }
      return
    }
    if (stats.isDirectory()) {
      await this.watchTree(path, true)
      return
    }
    if (!stats.isFile() && !stats.isSymbolicLink()) return
    if (!parent.files.has(name)) {
      parent.files.add(name)
      this.seen.set(path, identity(stats))
      this.emit('add', path)
      return
    }
    if (this.seen.get(path) === identity(stats)) return
    this.seen.set(path, identity(stats))
    this.emit('change', path)
  }

  // rescan applies every entry of dir after an event that named no file.
  private async rescan(dir: string): Promise<void> {
    const known = this.dirs.get(dir)
    if (!known) return
    const names = await readdir(dir).catch(() => [] as string[])
    for (const name of new Set([...known.files, ...names]))
      await this.update(join(dir, name))
  }

  // unwatchTree stops watching dir and below, emitting unlink for its files.
  private unwatchTree(dir: string): void {
    for (const [path, { watcher, files }] of this.dirs) {
      if (path !== dir && !path.startsWith(dir + sep)) continue
      watcher.close()
      this.dirs.delete(path)
      for (const name of files) {
        this.seen.delete(join(path, name))
        this.emit('unlink', join(path, name))
      }
    }
  }

  // updateExtra applies one event on a file outside the root. A rename
  // replaces the inode the watch held, so the watch is renewed.
  private async updateExtra(path: string): Promise<void> {
    if (this.closed) return
    const stats = await lstat(path).catch(() => undefined)
    this.extra.get(path)?.close()
    this.extra.delete(path)
    if (!stats) {
      this.emit('unlink', path)
      return
    }
    this.addFile(path)
    if (this.seen.get(path) === identity(stats)) return
    this.seen.set(path, identity(stats))
    this.emit('change', path)
  }
}

// identity names one version of a file for change deduplication.
function identity(stats: Stats): string {
  return `${stats.ino}:${stats.size}:${stats.mtimeMs}`
}
