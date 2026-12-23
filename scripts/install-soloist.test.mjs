import assert from 'node:assert/strict'
import { execFileSync, spawnSync } from 'node:child_process'
import { createHash } from 'node:crypto'
import { chmod, mkdir, mkdtemp, readFile, readdir, rm, stat, writeFile } from 'node:fs/promises'
import { resolve } from 'node:path'
import test from 'node:test'

const root = resolve(import.meta.dirname, '..')
const testRoot = resolve(root, '.cache/deployment-tests')
await mkdir(testRoot, { recursive: true })

async function fixture(t, withKey = false, corruptShim = false, alsaDevice = '', architecture = 'amd64') {
  const directory = await mkdtemp(`${testRoot}/soloist-`)
  t.after(() => rm(directory, { recursive: true, force: true }))
  const install = `${directory}/app`
  const soloist = `${install}/soloist`
  const bin = `${directory}/bin`
  const units = `${directory}/units`
  for (const path of [bin, units, `${soloist}/current`, `${directory}/setup`, `${directory}/daemon`, `${directory}/shim`]) {
    await mkdir(path, { recursive: true })
  }
  await writeFile(`${soloist}/current/soloist`, 'old executable')
  await writeFile(`${install}/audioloader.env`, 'AL_LOG_LEVEL=debug\nAL_LISTENING_PORT=80\n')
  if (withKey) await writeFile(`${soloist}/soloist.env`, 'SOLOIST_API_KEY=fixture-key\nSOLOIST_DEVICE_NAME=Custom\n', { mode: 0o600 })
  for (const name of ['soloist.env', 'soloist.service', 'soloist-update.service', 'soloist-login-check.service', 'soloist-login-check.timer']) {
    await writeFile(`${directory}/setup/${name}`, await readFile(`${root}/deploy/soloist/${name}`))
  }
  if (alsaDevice) {
    const configPath = `${directory}/setup/soloist.env`
    const config = await readFile(configPath, 'utf8')
    await writeFile(configPath, config.replace(/^SOLOIST_ALSA_DEVICE=.*$/m, `SOLOIST_ALSA_DEVICE=${alsaDevice}`))
    if (withKey) await writeFile(`${soloist}/soloist.env`, 'SOLOIST_API_KEY=fixture-key\nSOLOIST_DEVICE_NAME=Custom\nSOLOIST_ALSA_DEVICE=plughw:CARD=OldCard,DEV=0\n', { mode: 0o600 })
  }
  await writeFile(`${directory}/setup/run-soloist.sh`, await readFile(`${root}/scripts/run-soloist.sh`))
  await writeFile(`${directory}/setup/update-soloist.sh`, await readFile(`${root}/scripts/update-soloist.sh`))
  await writeFile(`${directory}/setup/check-soloist-login.sh`, await readFile(`${root}/scripts/check-soloist-login.sh`))
  await writeFile(`${directory}/daemon/soloist`, '#!/usr/bin/env bash\necho "Soloist fixture"\n')
  await writeFile(`${directory}/shim/libpulse.so.0`, 'shim fixture')
  await writeFile(`${directory}/shim/LICENSE`, 'MIT fixture')
  execFileSync('tar', ['-czf', `${directory}/daemon.tar.gz`, '-C', `${directory}/daemon`, '.'])
  execFileSync('tar', ['-czf', `${directory}/shim.tar.gz`, '-C', `${directory}/shim`, '.'])
  const digest = createHash('sha256').update(await readFile(`${directory}/shim.tar.gz`)).digest('hex')
  const platform = (await readFile(`${root}/scripts/platform.sh`, 'utf8')).replace(/[0-9a-f]{64}/g, corruptShim ? '0'.repeat(64) : digest)
  await writeFile(`${directory}/setup/platform.sh`, platform)
  const log = `${directory}/commands.log`
  const mocks = {
    id: 'echo fixture-user',
    dpkg: `echo ${architecture}`,
    ldd: 'echo "libasound.so.2 => /usr/lib/libasound.so.2"',
    wget: 'printf "download %s\\n" "${@: -1}" >> "$SOLOIST_TEST_LOG"\nwhile [[ $1 != -O ]]; do shift; done\noutput=$2\nif [[ ${@: -1} == *soloist-builds.spotifycdn.com* ]]; then cp "$SOLOIST_TEST_DIR/daemon.tar.gz" "$output"; else cp "$SOLOIST_TEST_DIR/shim.tar.gz" "$output"; fi',
    systemctl: 'printf "systemctl %s\\n" "$*" >> "$SOLOIST_TEST_LOG"',
  }
  for (const [name, body] of Object.entries(mocks)) {
    await writeFile(`${bin}/${name}`, `#!/usr/bin/env bash\nset -euo pipefail\n${body}\n`)
    await chmod(`${bin}/${name}`, 0o755)
  }
  const installer = (await readFile(`${root}/scripts/install-soloist-remote.sh`, 'utf8'))
    .replaceAll('$HOME/.local/share/audioloader', install)
    .replaceAll('$HOME/.config/systemd/user', units)
  await writeFile(`${directory}/install.sh`, installer)
  function run() {
    execFileSync('tar', ['-czf', `${install}/soloist-setup.tar.gz`, '-C', `${directory}/setup`, '.'])
    return spawnSync('bash', [`${directory}/install.sh`, 'fixture-user', architecture], {
      encoding: 'utf8',
      env: { ...process.env, PATH: `${bin}:${process.env.PATH}`, SOLOIST_TEST_DIR: directory, SOLOIST_TEST_LOG: log },
    })
  }
  const result = run()
  return { install, soloist, units, log, result, run }
}

test('installs a private key template and waits for operator activation', async (t) => {
  const f = await fixture(t)
  assert.equal(f.result.status, 0, f.result.stderr)
  assert.match(f.result.stdout, /not activated/)
  assert.equal((await stat(`${f.soloist}/soloist.env`)).mode & 0o777, 0o600)
  assert.match(await readFile(`${f.soloist}/soloist.env`, 'utf8'), /^SOLOIST_API_KEY=$/m)
  assert.match(await readFile(`${f.install}/audioloader.env`, 'utf8'), /AL_LOG_LEVEL=debug/)
  assert.match(await readFile(`${f.install}/audioloader.env`, 'utf8'), /AL_SOLOIST_URL=ws:\/\/127.0.0.1:9878/)
  assert.deepEqual((await readdir(f.soloist)).sort(), ['.runtime.lock', 'cache', 'current', 'data', 'soloist.env'])
  assert.match(await readFile(`${f.units}/soloist.service`, 'utf8'), /OnFailure=soloist-update.service/)
  assert.match(await readFile(`${f.units}/soloist-update.service`, 'utf8'), /RestartSec=5min/)
  assert.equal((await stat(`${f.soloist}/current/update-soloist.sh`)).mode & 0o777, 0o755)
  assert.equal((await stat(`${f.soloist}/current/check-soloist-login.sh`)).mode & 0o777, 0o755)
  assert.match(await readFile(`${f.units}/soloist-login-check.timer`, 'utf8'), /OnUnitInactiveSec=30s/)
  const commands = await readFile(f.log, 'utf8')
  assert.match(commands, /soloist-builds.spotifycdn.com/)
  assert.doesNotMatch(commands, /enable --now soloist.service/)
  assert.doesNotMatch(commands, /apt|pacman|sudo/)
})

test('selects matching Soloist and pinned shim assets for each Debian userspace architecture', async (t) => {
  for (const [architecture, soloistArch] of [['amd64', 'x86_64'], ['arm64', 'arm64'], ['armhf', 'arm32']]) {
    const f = await fixture(t, false, false, '', architecture)
    assert.equal(f.result.status, 0, f.result.stderr)
    const commands = await readFile(f.log, 'utf8')
    assert.ok(commands.includes(`soloist_release_${soloistArch}.tar.gz`))
    assert.ok(commands.includes(`soloist-shim-0.2.13-${architecture}.tar.gz`))
    assert.ok((await readFile(`${f.soloist}/current/platform.sh`, 'utf8')).includes('detect_platform'))
  }
  const f = await fixture(t, false, false, '', 'riscv64')
  assert.notEqual(f.result.status, 0)
  assert.match(f.result.stderr, /unavailable for Debian riscv64/)
  assert.equal(await readFile(`${f.soloist}/current/soloist`, 'utf8'), 'old executable')
  assert.doesNotMatch(await readFile(f.log, 'utf8').catch(() => ''), /download|systemctl/)
})

test('preserves a supplied key and device settings when updating', async (t) => {
  const f = await fixture(t, true)
  assert.equal(f.result.status, 0, f.result.stderr)
  assert.equal(await readFile(`${f.soloist}/soloist.env`, 'utf8'), 'SOLOIST_API_KEY=fixture-key\nSOLOIST_DEVICE_NAME=Custom\n')
  assert.match(await readFile(f.log, 'utf8'), /enable --now soloist.service/)
  assert.match(await readFile(f.log, 'utf8'), /enable --now soloist-login-check.timer/)
  assert.doesNotMatch(f.result.stdout + f.result.stderr, /fixture-key/)
  assert.equal((await readdir(f.soloist)).some(name => name.startsWith('.staging.')), false)
})

test('applies the deployment card on fresh installs and updates without losing credentials', async (t) => {
  const device = 'plughw:CARD=AudioCard,DEV=2,SUBDEV=1'
  for (const withKey of [false, true]) {
    const f = await fixture(t, withKey, false, device)
    assert.equal(f.result.status, 0, f.result.stderr)
    const config = await readFile(`${f.soloist}/soloist.env`, 'utf8')
    assert.ok(config.includes(`SOLOIST_ALSA_DEVICE=${device}\n`))
    assert.equal(config.match(/^SOLOIST_ALSA_DEVICE=/gm).length, 1)
    if (withKey) {
      assert.match(config, /^SOLOIST_API_KEY=fixture-key$/m)
      assert.match(config, /^SOLOIST_DEVICE_NAME=Custom$/m)
    }
    assert.equal((await stat(`${f.soloist}/soloist.env`)).mode & 0o777, 0o600)
    assert.doesNotMatch(f.result.stdout + f.result.stderr, /fixture-key/)
  }
})

test('repeated environment updates add no blank lines and handle missing final newlines', async (t) => {
  const device = 'plughw:CARD=AudioCard,DEV=2'
  const f = await fixture(t, true, false, device)
  assert.equal(f.result.status, 0, f.result.stderr)
  const soloistPath = `${f.soloist}/soloist.env`
  const appPath = `${f.install}/audioloader.env`
  await writeFile(soloistPath, '# Private settings\nSOLOIST_API_KEY=fixture-key\n\n# Device\nSOLOIST_DEVICE_NAME=Custom')
  await writeFile(appPath, '# App settings\nAL_LOG_LEVEL=debug\n\n# Server\nAL_LISTENING_PORT=3400')
  const expectedSoloist = `# Private settings\nSOLOIST_API_KEY=fixture-key\n\n# Device\nSOLOIST_DEVICE_NAME=Custom\nSOLOIST_ALSA_DEVICE=${device}\n`
  const expectedApp = `# App settings\nAL_LOG_LEVEL=debug\n\n# Server\nAL_LISTENING_PORT=3400\nAL_SOLOIST_URL=ws://127.0.0.1:9878\nAL_SOLOIST_YIELD_PATH=${f.soloist}/alsa.yield\n`
  for (let attempt = 0; attempt < 3; attempt++) {
    const result = f.run()
    assert.equal(result.status, 0, result.stderr)
    assert.equal(await readFile(soloistPath, 'utf8'), expectedSoloist)
    assert.equal(await readFile(appPath, 'utf8'), expectedApp)
    assert.equal((await stat(soloistPath)).mode & 0o777, 0o600)
    assert.equal((await stat(appPath)).mode & 0o777, 0o600)
    assert.doesNotMatch(result.stdout + result.stderr, /fixture-key/)
  }
})

test('rejects a bad shim checksum before stopping or replacing the daemon', async (t) => {
  const f = await fixture(t, false, true)
  assert.notEqual(f.result.status, 0)
  assert.equal(await readFile(`${f.soloist}/current/soloist`, 'utf8'), 'old executable')
  assert.doesNotMatch(await readFile(f.log, 'utf8'), /systemctl/)
  assert.equal((await readdir(f.soloist)).some(name => name.startsWith('.staging.')), false)
})

test('launcher uses ALSA default for missing output and honors an explicit card', async (t) => {
  const directory = await mkdtemp(`${testRoot}/launcher-`)
  t.after(() => rm(directory, { recursive: true, force: true }))
  await mkdir(`${directory}/current`)
  await mkdir(`${directory}/bin`)
  await mkdir(`${directory}/data/settings/Users/fixture-user`, { recursive: true })
  await mkdir(`${directory}/data/settings/Users/new-user`, { recursive: true })
  await writeFile(`${directory}/data/settings/prefs`, 'keep.global=1\naudio.normalize_v2=true\n')
  await writeFile(`${directory}/data/settings/Users/fixture-user/prefs`, 'keep.user=2\naudio.normalize_v2=true\naudio.normalize_v2=true')
  await writeFile(`${directory}/current/run-soloist.sh`, await readFile(`${root}/scripts/run-soloist.sh`))
  // Capture the env invocation without loading a real audio library or player.
  await writeFile(`${directory}/bin/env`, '#!/usr/bin/env bash\nfor argument in "$@"; do\n  case "$argument" in APULSE_PLAYBACK_DEVICE=*) printf "%s" "${argument#*=}" > "$SOLOIST_LAUNCH_TEST_OUTPUT" ;; esac\ndone\n')
  await chmod(`${directory}/bin/env`, 0o755)
  for (const device of [undefined, '', 'plughw:CARD=AudioCard,DEV=1']) {
    const environment = {
      ...process.env,
      PATH: `${directory}/bin:${process.env.PATH}`,
      SOLOIST_API_KEY: 'fixture-key',
      AL_AUDIO_BACKEND: 'alsa',
      SOLOIST_LAUNCH_TEST_OUTPUT: `${directory}/device`,
    }
    delete environment.SOLOIST_ALSA_DEVICE
    if (device !== undefined) environment.SOLOIST_ALSA_DEVICE = device
    const result = spawnSync('bash', [`${directory}/current/run-soloist.sh`], { encoding: 'utf8', env: environment })
    assert.equal(result.status, 0, result.stderr)
    assert.equal(await readFile(`${directory}/device`, 'utf8'), device || 'default')
    assert.equal(await readFile(`${directory}/data/settings/prefs`, 'utf8'), 'keep.global=1\naudio.normalize_v2=false\n')
    assert.equal(await readFile(`${directory}/data/settings/Users/fixture-user/prefs`, 'utf8'), 'keep.user=2\naudio.normalize_v2=false\n')
    assert.equal(await readFile(`${directory}/data/settings/Users/new-user/prefs`, 'utf8'), 'audio.normalize_v2=false\n')
    assert.equal((await stat(`${directory}/data/settings/prefs`)).mode & 0o777, 0o600)
    assert.doesNotMatch(result.stdout + result.stderr, /fixture-key/)
  }
})

test('fixed output bypasses shim volume, forces startup to 100, and can be disabled', async t => {
  const directory = await mkdtemp(`${testRoot}/fixed-volume-`)
  t.after(() => rm(directory, { recursive: true, force: true }))
  await mkdir(`${directory}/current`)
  await mkdir(`${directory}/bin`)
  await writeFile(`${directory}/current/run-soloist.sh`, await readFile(`${root}/scripts/run-soloist.sh`))
  await writeFile(`${directory}/bin/env`, '#!/usr/bin/env bash\nprintf "%s\\n" "$@" > "$SOLOIST_LAUNCH_TEST_OUTPUT"\n')
  await chmod(`${directory}/bin/env`, 0o755)
  for (const [mode, fixed] of [['true', true], ['false', false], ['1', true], ['0', false], [undefined, false]]) {
    const env = {
      ...process.env,
      PATH: `${directory}/bin:${process.env.PATH}`,
      SOLOIST_API_KEY: 'fixture-key',
      SOLOIST_INITIAL_VOLUME: '23',
      AL_AUDIO_BACKEND: 'alsa',
      SOLOIST_LAUNCH_TEST_OUTPUT: `${directory}/arguments`,
    }
    delete env.SOLOIST_FIXED_VOLUME
    if (mode !== undefined) env.SOLOIST_FIXED_VOLUME = mode
    const result = spawnSync('bash', [`${directory}/current/run-soloist.sh`], { env, encoding: 'utf8' })
    assert.equal(result.status, 0, result.stderr)
    assert.doesNotMatch(result.stdout + result.stderr, /fixture-key/)
    const args = (await readFile(`${directory}/arguments`, 'utf8')).trim().split('\n')
    assert.equal(args[args.indexOf('--initial-volume') + 1], fixed ? '100' : '23')
    assert.equal(args.includes('APULSE_EXTERNAL_VOLUME=1'), fixed)
    assert.equal(args.includes('APULSE_OUTPUT_TRIM_DB=0'), fixed)
    assert.equal(args[args.indexOf('APULSE_EXTERNAL_VOLUME') - 1], '-u')
    assert.equal((await readdir(directory)).includes('fixed-volume'), fixed)
    if (fixed) assert.equal((await stat(`${directory}/fixed-volume`)).mode & 0o777, 0o600)
  }
  const result = spawnSync('bash', [`${directory}/current/run-soloist.sh`], {
    env: { ...process.env, SOLOIST_API_KEY: 'fixture-key', SOLOIST_FIXED_VOLUME: 'invalid' }, encoding: 'utf8',
  })
  assert.equal(result.status, 78)
})

test('launcher prefers a reachable Pulse server and retains explicit/unavailable ALSA fallback', async t => {
  const directory = await mkdtemp(`${testRoot}/pulse-launcher-`)
  t.after(() => rm(directory, { recursive: true, force: true }))
  await mkdir(`${directory}/current`)
  await mkdir(`${directory}/bin`)
  await writeFile(`${directory}/current/run-soloist.sh`, await readFile(`${root}/scripts/run-soloist.sh`))
  await writeFile(`${directory}/bin/pactl`, '#!/bin/sh\nexit "$PULSE_TEST_EXIT"\n', { mode: 0o755 })
  await writeFile(`${directory}/bin/env`, `#!/usr/bin/env bash
printf '%s\\n' "$@" >> "$SOLOIST_LAUNCH_TEST_OUTPUT"
if [[ " $* " == *' setup-api-key '* ]]; then cat > "$SOLOIST_LAUNCH_TEST_OUTPUT.key"; fi
`, { mode: 0o755 })
  for (const [mode, exit, expected] of [['auto', '0', 'pulse'], ['auto', '1', 'alsa'], ['alsa', '0', 'alsa'], ['pulse', '0', 'pulse'], ['pulse', '1', 'error']]) {
    const output = `${directory}/args-${mode}-${exit}`
    const result = spawnSync('bash', [`${directory}/current/run-soloist.sh`], {
      encoding: 'utf8',
      env: { ...process.env, PATH: `${directory}/bin:${process.env.PATH}`, AL_AUDIO_BACKEND: mode,
        PULSE_TEST_EXIT: exit, SOLOIST_API_KEY: 'fixture-key', SOLOIST_FIXED_VOLUME: 'true',
        SOLOIST_LAUNCH_TEST_OUTPUT: output },
    })
    assert.doesNotMatch(result.stdout + result.stderr, /fixture-key/)
    if (expected === 'error') {
      assert.equal(result.status, 78)
      continue
    }
    assert.equal(result.status, 0, result.stderr)
    assert.equal((await readFile(`${directory}/audio-backend`, 'utf8')).trim(), expected)
    const args = await readFile(output, 'utf8')
    if (expected === 'pulse') {
      assert.match(args, /setup-api-key/)
      assert.doesNotMatch(args, /fixture-key|--api-key|LD_PRELOAD=|APULSE_PLAYBACK_DEVICE=/)
      assert.match(args, /audioloader.fixed-volume=true/)
      assert.equal(await readFile(`${output}.key`, 'utf8'), 'fixture-key\n')
    } else {
      assert.match(args, /LD_PRELOAD=.*shim/)
      assert.match(args, /APULSE_EXTERNAL_VOLUME=1/)
    }
  }
})
