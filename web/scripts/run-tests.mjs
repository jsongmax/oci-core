import { build } from 'esbuild'
import { spawnSync } from 'node:child_process'
import { mkdtempSync, rmSync } from 'node:fs'
import { tmpdir } from 'node:os'
import path from 'node:path'
import { fileURLToPath } from 'node:url'

const __dirname = path.dirname(fileURLToPath(import.meta.url))
const webDir = path.resolve(__dirname, '..')
const tmpDir = mkdtempSync(path.join(tmpdir(), 'ocicore-web-tests-'))
const outfile = path.join(tmpDir, 'frontend.test.mjs')

try {
  await build({
    entryPoints: [path.join(webDir, 'tests', 'frontend.test.ts')],
    outfile,
    bundle: true,
    platform: 'node',
    format: 'esm',
    target: 'node20',
    tsconfig: path.join(webDir, 'tsconfig.json'),
    external: ['node:*'],
    define: {
      'import.meta.env.VITE_DEMO': '"false"',
      'import.meta.env.VITE_APP_VERSION': '"test"'
    }
  })

  const res = spawnSync(process.execPath, ['--test', outfile], {
    stdio: 'inherit'
  })
  process.exitCode = res.status ?? 1
} finally {
  rmSync(tmpDir, { recursive: true, force: true })
}
