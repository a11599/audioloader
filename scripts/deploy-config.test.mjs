import assert from 'node:assert/strict'
import { spawnSync } from 'node:child_process'
import { mkdir, mkdtemp, readFile, rm, writeFile } from 'node:fs/promises'
import { resolve } from 'node:path'
import test from 'node:test'

const root = resolve(import.meta.dirname, '..')
const testRoot = resolve(root, '.cache/deployment-tests')
await mkdir(testRoot, { recursive: true })

test('deployment account and host must come from a valid local configuration', async (t) => {
  const directory = await mkdtemp(`${testRoot}/config-`)
  t.after(() => rm(directory, { recursive: true, force: true }))
  function load() {
    return spawnSync('bash', ['-euc',
      'ROOT=$1; source "$2"; load_deploy_config; printf "%s|%s|%s" "$DEPLOY_USER" "$DEPLOY_HOST" "$DEPLOY_SCP_HOST"',
      'deploy-config-test', directory, `${root}/scripts/deploy-config.sh`], { encoding: 'utf8' })
  }
  const missing = load()
  assert.notEqual(missing.status, 0)
  assert.match(missing.stderr, /Missing deploy.local.env/)

  for (const user of ['music', 'other-user', 'audio_2']) {
    await writeFile(`${directory}/deploy.local.env`, `DEPLOY_USER='${user}'\nDEPLOY_HOST=audio-server\n`)
    const result = load()
    assert.equal(result.status, 0, result.stderr)
    assert.equal(result.stdout, `${user}|audio-server|audio-server`)
  }
  for (const host of ['audio-server', 'music.example.com', '192.0.2.10', '::1', '2001:db8::1']) {
    await writeFile(`${directory}/deploy.local.env`, `DEPLOY_USER=music\nDEPLOY_HOST='${host}'\n`)
    const result = load()
    assert.equal(result.status, 0, result.stderr)
    assert.equal(result.stdout, `music|${host}|${host.includes(':') ? `[${host}]` : host}`)
  }
  for (const host of ['', '-option', 'bad host', 'user@host', 'host;command', 'host:22']) {
    await writeFile(`${directory}/deploy.local.env`, `DEPLOY_USER=music\nDEPLOY_HOST='${host}'\n`)
    const result = load()
    assert.notEqual(result.status, 0)
    assert.match(result.stderr, /must define DEPLOY_HOST/)
  }
  for (const content of ['', 'DEPLOY_USER=\n', 'DEPLOY_USER="bad user"\n', 'DEPLOY_USER="-option"\n', 'DEPLOY_USER="user;command"\n']) {
    await writeFile(`${directory}/deploy.local.env`, content)
    const result = load()
    assert.notEqual(result.status, 0)
    assert.match(result.stderr, /valid Linux username/)
  }
})

test('Soloist copies the complete ALSA device string without adding a prefix', async (t) => {
  const directory = await mkdtemp(`${testRoot}/card-`)
  t.after(() => rm(directory, { recursive: true, force: true }))
  const valid = ['plughw:CARD=AudioCard,DEV=0', 'plughw:CARD=AudioCard,DEV=2,SUBDEV=1', 'plughw:0,1', 'hw:1,2,0', 'plug:CustomPCM', 'default']
  for (const card of [undefined, '', 'bad card', 'device\nINJECTED=value', ...valid]) {
    await writeFile(`${directory}/deploy.local.env`, `DEPLOY_USER=music\nDEPLOY_HOST=audio-server\n${card === undefined ? '' : `DEPLOY_ALSA_CARD='${card}'\n`}`)
    const result = spawnSync('bash', ['-euc',
      'ROOT=$1; source "$2"; load_soloist_deploy_config; ROOT=$3; write_soloist_env "$4"',
      'soloist-config-test', directory, `${root}/scripts/deploy-config.sh`, root, `${directory}/soloist.env`], { encoding: 'utf8' })
    if (valid.includes(card)) {
      assert.equal(result.status, 0, result.stderr)
      const config = await readFile(`${directory}/soloist.env`, 'utf8')
      assert.ok(config.includes(`SOLOIST_ALSA_DEVICE=${card}\n`))
      assert.match(config, /^SOLOIST_DEVICE_NAME=audio-server$/m)
      assert.equal(config.match(/^SOLOIST_ALSA_DEVICE=/gm).length, 1)
    } else {
      assert.notEqual(result.status, 0)
      assert.match(result.stderr, /must define DEPLOY_ALSA_CARD/)
    }
  }
})
