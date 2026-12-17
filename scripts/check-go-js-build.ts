#!/usr/bin/env bun

// check-go-js-build compiles the Go packages the browser build imports for
// GOOS=js GOARCH=wasm, so a package that builds for the host and not for the
// browser fails CI even when it has no js-only test for test-go-js to select.
//
// The packages are the web entry points and their import closure:
//   - the controller packages bldr.star links into the browser core plugin
//     (CORE_GO_PKGS) and the launcher (LAUNCHER_BROWSER_GO_PKGS), read from
//     bldr.star so a package added there joins the check without a list here;
//   - the plugin entrypoints every browser plugin imports, and the browser-only
//     packages that broke with CI green before this check existed.
// go build compiles each package's whole transitive import closure.
//
// Not covered, with the reason each stays out:
//   - GOOS=js GOARCH=wasm go build ./... fails today in packages the browser
//     never imports: go-mysql-server and its dependents, whose statfs call has
//     no js implementation, and core/release/publisher, which signs and
//     uploads releases from a server. They are native-only.
//   - Plugins bldr.star builds for native platforms only (for example
//     ./plugin/cli and ./core/resource/desktop/statusprojector) are not listed
//     in the arrays above.
//   - Prototype packages are experiments, not product.
// A browser entry point missing here is covered by adding it to
// browserPackages.

import { readFileSync } from 'node:fs'
import { join } from 'node:path'

// browserPackages are browser entry points and browser-only packages, as
// package patterns relative to the module root.
const browserPackages = [
  // bldr/plugin/entrypoint is the main every browser plugin worker imports.
  './bldr/plugin/entrypoint',
  // bldr/devtool/web/entrypoint is the browser devtool entry point.
  './bldr/devtool/web/entrypoint',
  // bldr/plugin/host/export is the host export the browser core links, which
  // core_go_pkgs() adds ahead of CORE_GO_PKGS.
  './bldr/plugin/host/export',
  // db/volume/browser is the OPFS and IndexedDB volume. A browser-only break
  // here passed CI with no js-only test.
  './db/volume/browser',
  // core/resource/debugdb has browser-only benchmark resources, which broke
  // the same way.
  './core/resource/debugdb',
  // plugin/wasivm/kernel/engine/browser is the browser WASI engine.
  './plugin/wasivm/kernel/engine/browser',
]

// starArrays are the bldr.star lists of Go packages linked into browser builds.
const starArrays = ['CORE_GO_PKGS', 'LAUNCHER_BROWSER_GO_PKGS']

// modulePath is the Go module, which bldr.star spells in full for some packages.
const modulePath = 'github.com/s4wave/spacewave/'

// parseStarPackages returns the packages of the named top-level list in
// bldr.star source, as patterns relative to the module root.
export function parseStarPackages(source: string, name: string): string[] {
  const match = new RegExp(name + '\\s*=\\s*\\[(.*?)\\n\\]', 's').exec(source)
  if (!match) {
    throw new Error('check-go-js-build: bldr.star has no list ' + name)
  }
  const pkgs = [...match[1].matchAll(/"([^"]+)"/g)].map((m) => m[1])
  if (pkgs.length === 0) {
    throw new Error('check-go-js-build: bldr.star list ' + name + ' is empty')
  }
  return pkgs.map((pkg) =>
    pkg.startsWith(modulePath) ? './' + pkg.slice(modulePath.length) : pkg,
  )
}

// selectPackages returns the sorted packages to compile.
export function selectPackages(starSource: string): string[] {
  const pkgs = new Set(browserPackages)
  for (const name of starArrays) {
    for (const pkg of parseStarPackages(starSource, name)) {
      pkgs.add(pkg)
    }
  }
  return [...pkgs].sort()
}

if (import.meta.main) {
  const root = join(import.meta.dir, '..')
  const pkgs = selectPackages(readFileSync(join(root, 'bldr.star'), 'utf8'))
  if (process.argv[2] === '--list') {
    console.log(pkgs.join('\n'))
    process.exit(0)
  }

  // Compile every package, discarding the output. A failure names its package.
  console.log(
    'check-go-js-build: GOOS=js GOARCH=wasm go build ' +
      pkgs.length +
      ' packages',
  )
  const proc = Bun.spawnSync(['go', 'build', '-o', '/dev/null', ...pkgs], {
    cwd: root,
    env: { ...process.env, GOOS: 'js', GOARCH: 'wasm' },
    stdout: 'inherit',
    stderr: 'inherit',
  })
  if (proc.exitCode !== 0) {
    console.error(
      'check-go-js-build: a browser package does not build for js/wasm',
    )
  }
  process.exit(proc.exitCode ?? 1)
}
