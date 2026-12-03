const assert = require('node:assert/strict')
const { readFileSync, readdirSync } = require('node:fs')
const { join, relative } = require('node:path')
const test = require('node:test')
const vm = require('node:vm')
const { buildSync, transformSync } = require('esbuild')

const root = join(__dirname, '..')

function loadWithoutBrowser(code) {
  const module = { exports: {} }
  const sandbox = {
    module,
    exports: module.exports,
    require(name) {
      assert.fail(`Analytics must not load a runtime dependency: ${name}`)
    }
  }
  for (const name of [
    'window',
    'document',
    'navigator',
    'localStorage',
    'sessionStorage',
    'fetch',
    'XMLHttpRequest'
  ]) {
    Object.defineProperty(sandbox, name, {
      get() {
        assert.fail(`Analytics must not access ${name}`)
      }
    })
  }
  vm.runInNewContext(code, sandbox)
  return module.exports
}

test('legacy telemetry calls cannot collect data or re-enable reporting', () => {
  const source = readFileSync(join(root, 'src/utils/telemetry.ts'), 'utf8')
  const { code } = transformSync(source, { loader: 'ts', format: 'cjs' })
  const { default: telemetry, mixpanel } = loadWithoutBrowser(code)

  for (let i = 0; i < 2; i++) {
    telemetry.init('https://analytics.invalid', 'unused-project-token')
    telemetry.enable('test-version', { source: 'compatibility-test' })
    telemetry.identifyUser('test-user')
    telemetry.trackRouteChange('/topsql')
    mixpanel.track('test-event', { value: 1 })
  }
})

test('feature telemetry wrappers bundle without the analytics SDK and remain callable', () => {
  const entries = []
  function visit(dir) {
    for (const item of readdirSync(dir, { withFileTypes: true })) {
      const path = join(dir, item.name)
      if (item.isDirectory()) visit(path)
      else if (item.name === 'telemetry.ts') entries.push(path)
    }
  }
  visit(join(root, 'src/apps'))
  assert.ok(entries.length > 0)

  const result = buildSync({
    absWorkingDir: root,
    entryPoints: entries,
    outdir: 'telemetry-test-output',
    bundle: true,
    write: false,
    metafile: true,
    platform: 'browser',
    format: 'cjs'
  })
  assert.equal(
    Object.keys(result.metafile.inputs).some((path) =>
      path.includes('node_modules')
    ),
    false
  )
  for (const file of result.outputFiles) {
    const { telemetry } = loadWithoutBrowser(file.text)
    for (const [name, track] of Object.entries(telemetry)) {
      assert.doesNotThrow(
        () => track(0, 0, 0),
        `${relative(root, file.path)}: ${name}`
      )
    }
  }
})
