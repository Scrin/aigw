// Writes the web UI's third-party notices: each package the built UI includes (the runtime dependencies, and theirs,
// and the build tools whose own code the build puts in, intoBundle), with its licence and NOTICE files. The file is
// committed beside the Go package that embeds the UI; a binary built with -tags embed carries it after the Go
// notices (`aigw version --notices`), and the image ships it beside the licence.
//
//   node scripts/notices.mjs           write internal/webui/third-party-notices.txt
//   node scripts/notices.mjs --check   fail if it isn't what the installed packages would write (npm run check)
import { readFileSync, readdirSync, writeFileSync } from 'node:fs'
import { createRequire } from 'node:module'
import { dirname, join } from 'node:path'
import { fileURLToPath } from 'node:url'

const web = join(dirname(fileURLToPath(import.meta.url)), '..')
const out = join(web, '../internal/webui/third-party-notices.txt')
const heading = "## The web UI's packages"

// The licences a package in the UI may have: each compatible with aigw's GPL-3.0-or-later.
const compatible = new Set(['MIT', 'ISC', 'BSD-2-Clause', 'BSD-3-Clause', 'Apache-2.0', '0BSD', 'Unlicense', 'CC0-1.0'])

// intoBundle are build tools whose own code ends up in the built UI, without their dependencies: Tailwind's base
// styles in the CSS, and Vite's module-preload helper in the JavaScript. Their licence files are cut at a heading
// when the rest is about what the tool bundles for itself, not what it puts in the UI.
const intoBundle = { tailwindcss: undefined, vite: '# Licenses of bundled dependencies' }

// dirOf finds a package's directory as Node resolves it from `from`, by walking up its node_modules.
function dirOf(name, from) {
  const require = createRequire(join(from, 'package.json'))
  for (const base of require.resolve.paths(name) ?? []) {
    try {
      readFileSync(join(base, name, 'package.json'))
      return join(base, name)
    } catch {
      // not in this node_modules
    }
  }
  throw new Error(`${name}: not installed (run npm ci)`)
}

const found = new Map()
function walk(name, from, alone = false, cut = undefined) {
  const dir = dirOf(name, from)
  if (found.has(dir)) return
  const pkg = JSON.parse(readFileSync(join(dir, 'package.json'), 'utf8'))
  const files = readdirSync(dir)
    .filter((f) => /^(licen[cs]e|copying|notice)/i.test(f))
    .sort()
  if (files.length === 0) throw new Error(`${pkg.name} ${pkg.version} has no licence file (${dir})`)
  if (!compatible.has(pkg.license)) {
    throw new Error(
      `${pkg.name} ${pkg.version} is under ${pkg.license}, which isn't known to be compatible with GPL-3.0`,
    )
  }
  found.set(dir, { name: pkg.name, version: pkg.version, license: pkg.license, dir, files, cut })
  if (alone) return
  for (const dep of Object.keys(pkg.dependencies ?? {})) walk(dep, dir)
}

const root = JSON.parse(readFileSync(join(web, 'package.json'), 'utf8'))
for (const dep of Object.keys(root.dependencies ?? {})) walk(dep, web)
for (const [tool, cut] of Object.entries(intoBundle)) walk(tool, web, true, cut)

// text is a licence file's text, cut where the package says the rest isn't about what's in the UI.
function text(p, f) {
  const s = readFileSync(join(p.dir, f), 'utf8')
  const i = p.cut ? s.indexOf(p.cut) : -1
  return (i >= 0 ? s.slice(0, i) : s).trimEnd()
}

const parts = [`${heading}\n`]
for (const p of [...found.values()].sort((a, b) => a.name.localeCompare(b.name))) {
  parts.push(`### ${p.name} ${p.version} (${p.license})\n`)
  for (const f of p.files) parts.push(`${f}:\n\n${text(p, f)}\n`)
}
const notices = parts.join('\n') + '\n'

if (process.argv.includes('--check')) {
  let current = ''
  try {
    current = readFileSync(out, 'utf8')
  } catch {
    // missing: out of date
  }
  if (current !== notices) {
    console.error(`notices: ${out} is out of date: run npm run notices`)
    process.exit(1)
  }
  console.log(`notices: ${found.size} packages, current`)
} else {
  writeFileSync(out, notices)
  console.log(`notices: ${found.size} packages → ${out}`)
}
