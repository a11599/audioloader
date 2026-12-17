import assert from 'node:assert/strict'
import { execFileSync, spawnSync } from 'node:child_process'
import { chmod, lstat, mkdir, mkdtemp, readFile, readdir, rm, symlink, writeFile } from 'node:fs/promises'
import { resolve } from 'node:path'
import test from 'node:test'

const root = resolve(import.meta.dirname, '..')
const testRoot = resolve(root, '.cache/deployment-tests')
await mkdir(testRoot, { recursive: true })

async function fixture(t, withSetcap = true) {
  const directory = await mkdtemp(`${testRoot}/install-`)
  t.after(() => rm(directory, { recursive: true, force: true }))
  const install = `${directory}/app`
  const units = `${directory}/units`
  const bin = `${directory}/bin`
  const log = `${directory}/commands.log`
  for (const path of [bin, units, `${install}/db`, `${install}/releases/old`, `${directory}/package`]) {
    await mkdir(path, { recursive: true })
  }
  await writeFile(`${install}/releases/old/audioloader`, 'old binary')
  await symlink(`${install}/releases/old`, `${install}/current`)
  await symlink(`${install}/releases/old`, `${install}/current.next`)
  await writeFile(`${install}/db/favorites.json`, 'client data')
  await writeFile(`${install}/app-config.json`, '{"servicesBasePath":"/custom"}')
  await writeFile(`${install}/audioloader.env`, 'AL_LOG_LEVEL=debug\nAL_MPD_HOST=custom-host\nAL_LISTENING_PORT=3400\n AL_LISTENING_PORT="3400"\n')

  const mocks = {
    id: 'echo fixture-user',
    dpkg: 'echo "${DEPLOY_TEST_HOST_ARCH:-amd64}"',
    loginctl: 'echo yes',
    sudo: 'printf "sudo %s\\n" "$*" >> "$DEPLOY_TEST_LOG"\n[[ $1 == -n ]]\nif [[ ${DEPLOY_TEST_SUDO_FAILURE:-0} == 1 ]]; then echo "sudo: a password is required" >&2; exit 1; fi\nshift\nexec "$@"',
    setcap: 'printf "setcap %s\\n" "$*" >> "$DEPLOY_TEST_LOG"\n[[ ${DEPLOY_TEST_CAP_FAILURE:-0} == 0 ]]',
    systemctl: 'printf "systemctl %s\\n" "$*" >> "$DEPLOY_TEST_LOG"\nif [[ $* == *restart* && ${DEPLOY_TEST_START_FAILURE:-0} == 1 ]]; then exit 1; fi',
    journalctl: 'echo "journal captured" >&2',
  }
  for (const [name, body] of Object.entries(mocks)) {
    await writeFile(`${bin}/${name}`, `#!/usr/bin/env bash\nset -euo pipefail\n${body}\n`)
    await chmod(`${bin}/${name}`, 0o755)
  }
  // Rewrite only deployment paths in this isolated copy; never change HOME or
  // run the actual installer against the real host or the local user service.
  let installer = (await readFile(`${root}/scripts/install-remote.sh`, 'utf8'))
    .replaceAll('$HOME/.local/share/audioloader', install)
    .replaceAll('$HOME/.config/systemd/user', units)
  if (!withSetcap) {
    // Hide both discovery paths without depending on the development host's tools.
    installer = installer
      .replace('SETCAP=$(command -v setcap || true)', 'SETCAP=')
      .replaceAll('/usr/sbin/setcap', `${directory}/missing-setcap`)
  }
  await writeFile(`${directory}/install.sh`, installer)

  async function archive() {
    await writeFile(`${directory}/package/audioloader`, 'new binary')
    await writeFile(`${directory}/package/audioloader.env`, 'AL_LISTENING_PORT=3400\n')
    await writeFile(`${directory}/package/audioloader.service`, await readFile(`${root}/deploy/audioloader.service`))
    execFileSync('tar', ['-czf', `${install}/incoming.tar.gz`, '-C', `${directory}/package`, '.'])
  }
  await archive()
  function run(extra = {}, user = 'fixture-user', architecture = 'amd64') {
    return spawnSync('bash', [`${directory}/install.sh`, user, architecture], {
      encoding: 'utf8',
      env: { ...process.env, PATH: `${bin}:${process.env.PATH}`, DEPLOY_TEST_LOG: log, ...extra },
    })
  }
  return { install, units, log, archive, run }
}

test('rejects a different target account before changing the installation', async (t) => {
  const f = await fixture(t)
  const result = f.run({}, 'other-user')
  assert.notEqual(result.status, 0)
  assert.match(result.stderr, /expects other-user/)
  assert.equal(await readFile(`${f.install}/current/audioloader`, 'utf8'), 'old binary')
})

test('accepts matching Debian architectures and rejects a changed target before installation', async (t) => {
  for (const architecture of ['amd64', 'arm64', 'armhf', 'riscv64']) {
    const f = await fixture(t)
    const result = f.run({ DEPLOY_TEST_HOST_ARCH: architecture }, 'fixture-user', architecture)
    assert.equal(result.status, 0, result.stderr)
    assert.equal(await readFile(`${f.install}/current/audioloader`, 'utf8'), 'new binary')
  }
  const f = await fixture(t)
  const result = f.run({ DEPLOY_TEST_HOST_ARCH: 'armhf' }, 'fixture-user', 'arm64')
  assert.notEqual(result.status, 0)
  assert.equal(await readFile(`${f.install}/current/audioloader`, 'utf8'), 'old binary')
})

test('deploys only current, migrates historical layout, and preserves client settings', async (t) => {
  const f = await fixture(t)
  const result = f.run()
  assert.equal(result.status, 0, result.stderr)
  assert.equal((await lstat(`${f.install}/current`)).isDirectory(), true)
  assert.equal(await readFile(`${f.install}/current/audioloader`, 'utf8'), 'new binary')
  assert.equal(await readFile(`${f.install}/db/favorites.json`, 'utf8'), 'client data')
  assert.equal((await readdir(`${f.install}/current`)).includes('static'), false)
  assert.equal(await readFile(`${f.install}/app-config.json`, 'utf8'), '{"servicesBasePath":"/custom"}')
  const settings = await readFile(`${f.install}/audioloader.env`, 'utf8')
  assert.equal(settings, 'AL_LOG_LEVEL=debug\nAL_MPD_HOST=custom-host\nAL_LISTENING_PORT=3400\n AL_LISTENING_PORT="3400"\n')
  const entries = await readdir(f.install)
  assert.deepEqual(entries.sort(), ['app-config.json', 'audioloader.env', 'current', 'db'])
  const commands = await readFile(f.log, 'utf8')
  assert.match(commands, /setcap cap_net_bind_service=\+ep .*\.incoming\.[^/]+\/audioloader/)
  assert.ok(commands.indexOf('setcap ') < commands.indexOf('systemctl --user stop'))
  assert.ok(commands.indexOf('systemctl --user stop') < commands.indexOf('systemctl --user restart'))

  // A second deployment replaces the real directory and removes stale files.
  await writeFile(`${f.install}/current/obsolete`, 'stale')
  await f.archive()
  const second = f.run()
  assert.equal(second.status, 0, second.stderr)
  assert.equal((await readdir(`${f.install}/current`)).includes('obsolete'), false)
  assert.deepEqual((await readdir(f.install)).sort(), entries.sort())
})

test('sudo denial and setcap failure print a bold yellow warning and continue deployment', async (t) => {
  for (const failure of ['DEPLOY_TEST_SUDO_FAILURE', 'DEPLOY_TEST_CAP_FAILURE']) {
    const f = await fixture(t)
    const settings = await readFile(`${f.install}/audioloader.env`, 'utf8')
    const result = f.run({ [failure]: '1' })
    assert.equal(result.status, 0, result.stderr)
    assert.match(result.stderr, /\u001b\[1;33mWARNING: could not grant low-port permission;.*ports below 1024.*\u001b\[0m/)
    assert.equal(await readFile(`${f.install}/current/audioloader`, 'utf8'), 'new binary')
    assert.equal(await readFile(`${f.install}/audioloader.env`, 'utf8'), settings)
    assert.match(await readFile(f.log, 'utf8'), /systemctl --user restart audioloader.service/)
    assert.equal((await readdir(f.install)).some(name => name.startsWith('.incoming.')), false)
  }
})

test('missing setcap prints a bold yellow warning and continues deployment', async (t) => {
  const f = await fixture(t, false)
  const settings = await readFile(`${f.install}/audioloader.env`, 'utf8')
  const result = f.run()
  assert.equal(result.status, 0, result.stderr)
  assert.match(result.stderr, /\u001b\[1;33mWARNING: setcap is unavailable;.*ports below 1024.*\u001b\[0m/)
  assert.equal(await readFile(`${f.install}/current/audioloader`, 'utf8'), 'new binary')
  assert.equal(await readFile(`${f.install}/audioloader.env`, 'utf8'), settings)
  const commands = await readFile(f.log, 'utf8')
  assert.doesNotMatch(commands, /setcap|sudo/)
  assert.match(commands, /systemctl --user restart audioloader.service/)
})

test('preserves low, high, and unspecified ports while granting low-port capability', async (t) => {
  for (const port of ['81', '8080', undefined]) {
    const f = await fixture(t)
    const settings = `AL_LOG_LEVEL=debug\n${port === undefined ? '' : `AL_LISTENING_PORT=${port}\n`}`
    await writeFile(`${f.install}/audioloader.env`, settings)
    const result = f.run()
    assert.equal(result.status, 0, result.stderr)
    assert.equal(await readFile(`${f.install}/audioloader.env`, 'utf8'), settings)
    assert.match(await readFile(f.log, 'utf8'), /setcap cap_net_bind_service=\+ep .*\/audioloader/)
  }
})

test('fresh deployment needs no external frontend configuration or static directory', async (t) => {
  const f = await fixture(t)
  await rm(`${f.install}/app-config.json`)
  await rm(`${f.install}/audioloader.env`)
  const result = f.run()
  assert.equal(result.status, 0, result.stderr)
  assert.deepEqual((await readdir(f.install)).sort(), ['audioloader.env', 'current', 'db'])
  assert.equal((await readdir(`${f.install}/current`)).includes('static'), false)
  assert.equal(await readFile(`${f.install}/audioloader.env`, 'utf8'), 'AL_LISTENING_PORT=3400\n')
})

test('startup failure reports logs and retains only the newly installed application', async (t) => {
  const f = await fixture(t)
  const result = f.run({ DEPLOY_TEST_START_FAILURE: '1' })
  assert.notEqual(result.status, 0)
  assert.match(result.stderr, /journal captured/)
  assert.equal(await readFile(`${f.install}/current/audioloader`, 'utf8'), 'new binary')
  assert.deepEqual((await readdir(f.install)).sort(), ['app-config.json', 'audioloader.env', 'current', 'db'])
})
