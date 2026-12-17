import assert from 'node:assert/strict'
import { execFileSync, spawnSync } from 'node:child_process'
import { chmod, copyFile, mkdir, mkdtemp, readFile, rm, stat, writeFile } from 'node:fs/promises'
import { resolve } from 'node:path'
import test from 'node:test'

const root = resolve(import.meta.dirname, '..')
const testRoot = resolve(root, '.cache/deployment-tests')
await mkdir(testRoot, { recursive: true })

async function fixture(t) {
  const directory = await mkdtemp(`${testRoot}/platform-`)
  t.after(() => rm(directory, { recursive: true, force: true }))
  for (const path of ['scripts', 'deploy/soloist', 'svelte-frontend', 'server', 'bin']) {
    await mkdir(`${directory}/${path}`, { recursive: true })
  }
  const scripts = ['deploy.sh', 'deploy-soloist.sh', 'deploy-config.sh', 'platform.sh', 'install-remote.sh', 'install-soloist-remote.sh', 'check-startup.sh', 'run-soloist.sh', 'update-soloist.sh', 'check-soloist-login.sh']
  const templates = ['audioloader.env', 'audioloader.service', 'soloist/soloist.env', 'soloist/soloist.service', 'soloist/soloist-update.service', 'soloist/soloist-login-check.service', 'soloist/soloist-login-check.timer']
  for (const name of scripts) {
    await copyFile(`${root}/scripts/${name}`, `${directory}/scripts/${name}`)
    await chmod(`${directory}/scripts/${name}`, 0o755)
  }
  for (const name of templates) await copyFile(`${root}/deploy/${name}`, `${directory}/deploy/${name}`)
  await writeFile(`${directory}/deploy.local.env`, 'DEPLOY_USER=music\nDEPLOY_HOST=audio-server\nDEPLOY_ALSA_CARD=plughw:CARD=AudioCard,DEV=1\n')
  await writeFile(`${directory}/svelte-frontend/build.sh`, '#!/usr/bin/env bash\necho frontend >> "$PLATFORM_TEST_LOG"\n', { mode: 0o755 })
  const mocks = {
    ssh: `printf 'ssh %s\\n' "$*" >> "$PLATFORM_TEST_LOG"
if [[ $* == *'dpkg --print-architecture'* ]]; then
  [[ \${PLATFORM_TEST_PROBE_FAIL:-0} == 0 ]] || exit 255
  echo "$PLATFORM_TEST_ARCH"
elif [[ $* == *'bash -s'* ]]; then cat >/dev/null; fi`,
    scp: 'printf "scp %s\\n" "$*" >> "$PLATFORM_TEST_LOG"',
    npm: 'echo npm >> "$PLATFORM_TEST_LOG"',
    go: `printf 'go %s %s %s\\n' "$GOOS" "$GOARCH" "$GOARM" >> "$PLATFORM_TEST_LOG"
while [[ $1 != -o ]]; do shift; done
printf 'fake binary' > "$2"`,
  }
  for (const [name, body] of Object.entries(mocks)) {
    await writeFile(`${directory}/bin/${name}`, `#!/usr/bin/env bash\nset -euo pipefail\n${body}\n`, { mode: 0o755 })
  }
  function run(architecture, script = 'deploy.sh', args = [], extra = {}) {
    return spawnSync('bash', [`${directory}/scripts/${script}`, ...args], {
      encoding: 'utf8',
      env: { ...process.env, PATH: `${directory}/bin:${process.env.PATH}`, PLATFORM_TEST_LOG: `${directory}/commands.log`, PLATFORM_TEST_ARCH: architecture, ...extra },
    })
  }
  return { directory, run, log: () => readFile(`${directory}/commands.log`, 'utf8').catch(() => '') }
}

test('probes userspace architecture before building and deploys a matching Go artifact', async (t) => {
  for (const [architecture, goarch, goarm] of [['amd64', 'amd64', ''], ['arm64', 'arm64', ''], ['armhf', 'arm', '7'], ['riscv64', 'riscv64', '']]) {
    const f = await fixture(t)
    const result = f.run(architecture)
    assert.equal(result.status, 0, result.stderr)
    const log = await f.log()
    assert.ok(log.indexOf('dpkg --print-architecture') < log.indexOf('npm\n'))
    assert.ok(log.includes(`go linux ${goarch} ${goarm}\n`))
    assert.ok(log.includes(`audioloader-linux-${architecture}.tar.gz`))
    assert.ok(log.includes(`bash -s -- 'music' '${architecture}'`))
    assert.equal((await stat(`${f.directory}/dist/audioloader-linux-${architecture}.tar.gz`)).isFile(), true)
  }
})

test('failed probes and unsupported platforms stop before any build or deployment', async (t) => {
  for (const [architecture, script, extra] of [['unknown', 'deploy.sh', {}], ['riscv64', 'deploy-soloist.sh', {}], ['arm64', 'deploy.sh', { PLATFORM_TEST_PROBE_FAIL: '1' }]]) {
    const f = await fixture(t)
    const result = f.run(architecture, script, [], extra)
    assert.notEqual(result.status, 0)
    assert.doesNotMatch(await f.log(), /npm|frontend|go linux|scp|mkdir -p|bash -s/)
  }
})

test('build-only requires an explicit architecture and never contacts the target', async (t) => {
  const f = await fixture(t)
  await rm(`${f.directory}/deploy.local.env`)
  const missing = f.run('unknown', 'deploy.sh', ['--build-only'])
  assert.notEqual(missing.status, 0)
  assert.match(missing.stderr, /requires --arch/)
  const result = f.run('unknown', 'deploy-soloist.sh', ['--build-only', '--arch', 'armhf'])
  assert.equal(result.status, 0, result.stderr)
  const log = await f.log()
  assert.doesNotMatch(log, /ssh|scp/)
  assert.ok(log.includes('go linux arm 7\n'))
  const files = execFileSync('tar', ['-tzf', `${f.directory}/dist/soloist-setup.tar.gz`], { encoding: 'utf8' })
  assert.match(files, /platform.sh/)
})

test('Soloist preflights ARM targets and includes the platform helper and device settings', async (t) => {
  const f = await fixture(t)
  const result = f.run('arm64', 'deploy-soloist.sh')
  assert.equal(result.status, 0, result.stderr)
  const archive = `${f.directory}/dist/soloist-setup.tar.gz`
  const config = execFileSync('tar', ['-xOzf', archive, './soloist.env'], { encoding: 'utf8' })
  assert.match(config, /^SOLOIST_ALSA_DEVICE=plughw:CARD=AudioCard,DEV=1$/m)
  assert.match(await f.log(), /bash -s -- 'music' 'arm64'/)
})
