import { mkdir, readFile, rename, rm, writeFile } from 'node:fs/promises'
import { resolve } from 'node:path'

const root = resolve(import.meta.dirname, '..')
const srcDir = resolve(root, 'resource')
const dstDir = resolve(root, 'spacewave_resource/proto')
const manifestPath = resolve(root, '.protoc-manifest.json')
const protoFile = 'resource/resource.proto'
const generatedBasenames = [
  'resource_pb2.py',
  'resource_pb2.pyi',
  'resource_srpc.py',
  'resource_srpc.pyi',
]

// Python exposes a built-in `resource` module on Unix, so generated bindings
// for resource/resource.proto cannot be imported from a top-level `resource`
// package. Generate them via aptre, rewrite the self-import to a package-local
// relative import, and stage them under spacewave_resource/proto while keeping
// .protoc-manifest.json pointed at their final committed paths.
async function main() {
  const extraArgs = process.argv.slice(2).filter((arg) => arg !== '--')
  const proc = Bun.spawn(
    [
      process.execPath,
      'run',
      'go:aptre',
      '--',
      'generate',
      `--targets=${protoFile}`,
      '--language=python',
      '--rpc=starpc-python',
      ...extraArgs,
    ],
    {
      cwd: root,
      stdio: ['inherit', 'inherit', 'inherit'],
    },
  )
  const code = await proc.exited
  if (code !== 0) {
    process.exit(code)
  }

  await mkdir(dstDir, { recursive: true })
  for (const name of generatedBasenames) {
    const src = resolve(srcDir, name)
    const dst = resolve(dstDir, name)
    try {
      await rename(src, dst)
    } catch (err) {
      if ((err as NodeJS.ErrnoException).code !== 'ENOENT') {
        throw err
      }
    }
    if (name === 'resource_srpc.py' || name === 'resource_srpc.pyi') {
      const content = await readFile(dst, 'utf-8')
      const updated = content.replace(
        'from resource import (\n',
        'from . import (\n',
      )
      if (updated !== content) {
        await writeFile(dst, updated)
      }
    }
  }

  // Update the manifest Python run entry to reference the staged paths so
  // subsequent `bun run gen` runs see the files in place and stay a no-op.
  const manifest = JSON.parse(await readFile(manifestPath, 'utf-8')) as {
    runs: Record<
      string,
      {
        packages?: Record<
          string,
          { protoFiles?: string[]; generatedFiles?: string[] }
        >
      }
    >
  }
  const stagedPaths = generatedBasenames.map(
    (name) => `spacewave_resource/proto/${name}`,
  )
  let updatedManifest = false
  for (const run of Object.values(manifest.runs ?? {})) {
    for (const pkg of Object.values(run.packages ?? {})) {
      if (
        pkg.protoFiles?.includes(protoFile) &&
        pkg.generatedFiles?.some((f) => f.endsWith('.py') || f.endsWith('.pyi'))
      ) {
        if (
          JSON.stringify(pkg.generatedFiles) !== JSON.stringify(stagedPaths)
        ) {
          pkg.generatedFiles = stagedPaths
          updatedManifest = true
        }
      }
    }
  }
  if (updatedManifest) {
    await writeFile(manifestPath, JSON.stringify(manifest, null, 2) + '\n')
  }

  // Ensure no stale Python artifacts remain in resource/.
  for (const name of generatedBasenames) {
    await rm(resolve(srcDir, name), { force: true })
  }
}

await main()
