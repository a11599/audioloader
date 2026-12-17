import assert from 'node:assert/strict'
import { execFileSync, spawnSync } from 'node:child_process'
import { chmod, mkdir, mkdtemp, readFile, readdir, rm, writeFile } from 'node:fs/promises'
import { resolve } from 'node:path'
import test from 'node:test'

const root = resolve(import.meta.dirname, '..')
const testRoot = resolve(root, '.cache/deployment-tests')
await mkdir(testRoot, { recursive: true })
const oldBinary = '#!/usr/bin/env bash\necho "soloist expired fixture"\n'

async function fixture(t, options = {}) {
  const directory = await mkdtemp(`${testRoot}/expiry-`)
  t.after(() => rm(directory, { recursive: true, force: true }))
  for (const path of ['current/shim', 'bin', 'download', 'data', 'cache']) await mkdir(`${directory}/${path}`, { recursive: true })
  const binary = options.sameBinary ? oldBinary : `#!/usr/bin/env bash\necho "soloist fresh fixture"\nexit ${options.expiredDownload ? 10 : 0}\n`
  await writeFile(`${directory}/current/soloist`, oldBinary, { mode: 0o755 })
  await writeFile(`${directory}/current/platform.sh`, await readFile(`${root}/scripts/platform.sh`))
  await writeFile(`${directory}/current/update-soloist.sh`, await readFile(`${root}/scripts/update-soloist.sh`))
  await writeFile(`${directory}/download/soloist`, binary)
  await writeFile(`${directory}/soloist.env`, 'SOLOIST_API_KEY=fixture-key\nSOLOIST_DEVICE_NAME=Custom\n')
  await writeFile(`${directory}/data/session`, 'preserve session')
  await writeFile(`${directory}/cache/audio`, 'preserve cache')
  await writeFile(`${directory}/current/shim/libpulse.so.0`, 'preserve shim')
  await writeFile(`${directory}/state`, options.state || 'failed')
  if (options.corrupt) await writeFile(`${directory}/download.tar.gz`, 'truncated archive')
  else execFileSync('tar', ['-czf', `${directory}/download.tar.gz`, '-C', `${directory}/download`, '.'])
  const mocks = {
    dpkg: `echo ${options.architecture || 'amd64'}`,
    systemctl: `printf 'systemctl %s\\n' "$*" >> "$SOLOIST_UPDATE_LOG"
case "$*" in
  *'-p ActiveState'*) cat "$SOLOIST_UPDATE_ROOT/state" ;;
  *'-p Result'*) echo "\${SOLOIST_UPDATE_RESULT:-exit-code}" ;;
  *'-p ExecMainStatus'*) echo "\${SOLOIST_UPDATE_STATUS:-10}" ;;
  *'-p InvocationID'*) echo "\${SOLOIST_UPDATE_INVOCATION:-failure-1}" ;;
  *'start --no-block soloist.service'*) [[ \${SOLOIST_UPDATE_START_FAIL:-0} == 0 ]] ;;
  *) exit 2 ;;
esac`,
    wget: `echo download >> "$SOLOIST_UPDATE_LOG"
printf 'url %s\\n' "\${@: -1}" >> "$SOLOIST_UPDATE_LOG"
[[ \${SOLOIST_UPDATE_DOWNLOAD_FAIL:-0} == 0 ]] || exit 8
while [[ $1 != -O ]]; do shift; done
cp "$SOLOIST_UPDATE_ROOT/download.tar.gz" "$2"
if [[ -n \${SOLOIST_UPDATE_STATE_AFTER_DOWNLOAD:-} ]]; then echo "$SOLOIST_UPDATE_STATE_AFTER_DOWNLOAD" > "$SOLOIST_UPDATE_ROOT/state"; fi`,
    ldd: `if [[ \${SOLOIST_UPDATE_MISSING_LIBRARY:-0} == 1 ]]; then echo 'libmissing.so => not found'; else echo 'libasound.so.2 => /usr/lib/libasound.so.2'; fi`,
  }
  for (const [name, body] of Object.entries(mocks)) {
    await writeFile(`${directory}/bin/${name}`, `#!/usr/bin/env bash\nset -euo pipefail\n${body}\n`)
    await chmod(`${directory}/bin/${name}`, 0o755)
  }
  function run(extra = {}) {
    return spawnSync('bash', [`${directory}/current/update-soloist.sh`], {
      encoding: 'utf8',
      env: {
        ...process.env, PATH: `${directory}/bin:${process.env.PATH}`,
        SOLOIST_UPDATE_ROOT: directory, SOLOIST_UPDATE_LOG: `${directory}/commands.log`,
        ...extra,
      },
    })
  }
  return { directory, binary, run, log: () => readFile(`${directory}/commands.log`, 'utf8') }
}

async function checkPreserved(f) {
  assert.equal(await readFile(`${f.directory}/soloist.env`, 'utf8'), 'SOLOIST_API_KEY=fixture-key\nSOLOIST_DEVICE_NAME=Custom\n')
  assert.equal(await readFile(`${f.directory}/data/session`, 'utf8'), 'preserve session')
  assert.equal(await readFile(`${f.directory}/cache/audio`, 'utf8'), 'preserve cache')
  assert.equal(await readFile(`${f.directory}/current/shim/libpulse.so.0`, 'utf8'), 'preserve shim')
  assert.equal((await readdir(f.directory)).some(name => name.startsWith('.update.')), false)
}

test('expiry downloads a fresh binary, keeps user data, and queues a service start', async (t) => {
  const f = await fixture(t)
  const result = f.run()
  assert.equal(result.status, 0, result.stderr)
  assert.equal(await readFile(`${f.directory}/current/soloist`, 'utf8'), f.binary)
  assert.match(await f.log(), /systemctl --user start --no-block soloist.service/)
  assert.equal((await readdir(f.directory)).includes('.restart-pending'), false)
  await checkPreserved(f)
})

test('expiry updates select the platform binary and reject unsupported architectures before download', async (t) => {
  for (const [architecture, soloistArch] of [['amd64', 'x86_64'], ['arm64', 'arm64'], ['armhf', 'arm32']]) {
    const f = await fixture(t, { architecture })
    const result = f.run()
    assert.equal(result.status, 0, result.stderr)
    assert.ok((await f.log()).includes(`soloist_release_${soloistArch}.tar.gz`))
    await checkPreserved(f)
  }
  const f = await fixture(t, { architecture: 'riscv64' })
  const result = f.run()
  assert.notEqual(result.status, 0)
  assert.match(result.stderr, /unavailable for Debian riscv64/)
  assert.doesNotMatch(await f.log(), /download|start --no-block/)
  assert.equal(await readFile(`${f.directory}/current/soloist`, 'utf8'), oldBinary)
})
test('healthy, stopped, signalled, and non-expiry failures never download', async (t) => {
  for (const [state, result, status] of [['active', 'success', '0'], ['inactive', 'success', '10'], ['failed', 'exit-code', '78'], ['failed', 'signal', '10'], ['failed', 'exit-code', '1']]) {
    const f = await fixture(t, { state })
    const response = f.run({ SOLOIST_UPDATE_RESULT: result, SOLOIST_UPDATE_STATUS: status })
    assert.equal(response.status, 0, response.stderr)
    assert.doesNotMatch(await f.log(), /download|start --no-block/)
    assert.equal(await readFile(`${f.directory}/current/soloist`, 'utf8'), oldBinary)
  }
})

test('download, archive, dependency, and expiry validation failures preserve the old binary', async (t) => {
  for (const [options, environment] of [
    [{}, { SOLOIST_UPDATE_DOWNLOAD_FAIL: '1' }],
    [{ corrupt: true }, {}],
    [{}, { SOLOIST_UPDATE_MISSING_LIBRARY: '1' }],
    [{ expiredDownload: true }, {}],
    [{ sameBinary: true }, {}],
  ]) {
    const f = await fixture(t, options)
    const result = f.run(environment)
    assert.notEqual(result.status, 0)
    assert.equal(await readFile(`${f.directory}/current/soloist`, 'utf8'), oldBinary)
    assert.doesNotMatch(await f.log(), /start --no-block/)
    await checkPreserved(f)
  }
})

test('a later retry succeeds after the download becomes available', async (t) => {
  const f = await fixture(t)
  assert.notEqual(f.run({ SOLOIST_UPDATE_DOWNLOAD_FAIL: '1' }).status, 0)
  const result = f.run()
  assert.equal(result.status, 0, result.stderr)
  assert.equal(await readFile(`${f.directory}/current/soloist`, 'utf8'), f.binary)
  await checkPreserved(f)
})

test('a service-start failure retries the installed update without another download', async (t) => {
  const f = await fixture(t)
  assert.notEqual(f.run({ SOLOIST_UPDATE_START_FAIL: '1' }).status, 0)
  const result = f.run()
  assert.equal(result.status, 0, result.stderr)
  assert.equal((await f.log()).match(/^download$/gm).length, 1)
  assert.equal((await readdir(f.directory)).includes('.restart-pending'), false)
})

test('a stop during download cancels replacement and restart', async (t) => {
  const f = await fixture(t)
  const result = f.run({ SOLOIST_UPDATE_STATE_AFTER_DOWNLOAD: 'inactive' })
  assert.equal(result.status, 0, result.stderr)
  assert.equal(await readFile(`${f.directory}/current/soloist`, 'utf8'), oldBinary)
  assert.doesNotMatch(await f.log(), /start --no-block/)
  await checkPreserved(f)
})
