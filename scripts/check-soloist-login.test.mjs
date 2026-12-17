import assert from 'node:assert/strict'
import { spawnSync } from 'node:child_process'
import { rmSync } from 'node:fs'
import { chmod, mkdir, mkdtemp, readFile, rm, writeFile } from 'node:fs/promises'
import { resolve } from 'node:path'
import test from 'node:test'

const root = resolve(import.meta.dirname, '..')
const testRoot = resolve(root, '.cache/deployment-tests')
await mkdir(testRoot, { recursive: true })
const invocation = 'a'.repeat(32)
const state = (active = 'active', id = invocation, started = 100000000) =>
  `ActiveState=${active}\nInvocationID=${id}\nActiveEnterTimestampMonotonic=${started}\n`

async function fixture(t) {
  const directory = await mkdtemp(`${testRoot}/login-`)
  t.after(() => rm(directory, { recursive: true, force: true }))
  await mkdir(`${directory}/current`)
  await mkdir(`${directory}/bin`)
  const script = `${directory}/current/check-soloist-login.sh`
  await writeFile(script, await readFile(`${root}/scripts/check-soloist-login.sh`))
  const mocks = {
    systemctl: `
if [[ $2 == show ]]; then
  if [[ -f "$LOGIN_TEST_DIR/queried" && -f "$LOGIN_TEST_DIR/next-state" ]]; then
    cat "$LOGIN_TEST_DIR/next-state"
  else
    cat "$LOGIN_TEST_DIR/state"
  fi
  touch "$LOGIN_TEST_DIR/queried"
else
  printf '%s\\n' "$*" >> "$LOGIN_TEST_DIR/actions"
fi`,
    journalctl: `
printf '%s\\n' "$*" >> "$LOGIN_TEST_DIR/journal-queries"
cat "$LOGIN_TEST_DIR/events"`,
    awk: 'cat "$LOGIN_TEST_DIR/now"',
  }
  for (const [command, body] of Object.entries(mocks)) {
    await writeFile(`${directory}/bin/${command}`, `#!/usr/bin/env bash\nset -euo pipefail\n${body}\n`)
    await chmod(`${directory}/bin/${command}`, 0o755)
  }
  await writeFile(`${directory}/current/soloist`, '#!/usr/bin/env bash\ncat "$LOGIN_TEST_DIR/status"\nexit "${LOGIN_TEST_CLI_EXIT:-0}"\n')
  await chmod(`${directory}/current/soloist`, 0o755)
  await writeFile(`${directory}/state`, state())
  await writeFile(`${directory}/status`, 'soloist: reachable\n  logged in: no\n  active device: no\n')
  await writeFile(`${directory}/events`, 'restoring session\nlogin failed: private-fixture\n')
  await writeFile(`${directory}/now`, '200000000\n')
  await writeFile(`${directory}/actions`, '')
  const env = { ...process.env, PATH: `${directory}/bin:${process.env.PATH}`, LOGIN_TEST_DIR: directory }
  return {
    directory,
    put: (name, value) => writeFile(`${directory}/${name}`, value),
    run: (locked = false) => {
      rmSync(`${directory}/queried`, { force: true })
      const result = spawnSync(locked ? 'flock' : 'bash', locked ? [`${directory}/.runtime.lock`, 'bash', script] : [script], { env, encoding: 'utf8' })
      assert.equal(result.status, 0, result.stderr)
      assert.doesNotMatch(result.stdout + result.stderr, /private-fixture/)
      return result
    },
    actions: () => readFile(`${directory}/actions`, 'utf8'),
    env,
  }
}

test('retries failed offline session login and stops retrying after login succeeds', async t => {
  const f = await fixture(t)
  // Some CLI versions may signal a failed login with a nonzero exit status.
  f.env.LOGIN_TEST_CLI_EXIT = '1'
  assert.match(f.run().stdout, /restarting to retry login/)
  assert.equal(await f.actions(), '--user try-restart --no-block soloist.service\n')
  assert.match(await readFile(`${f.directory}/journal-queries`, 'utf8'), new RegExp(`_SYSTEMD_INVOCATION_ID=${invocation}`))
  await f.put('actions', '')
  await f.put('status', 'soloist: reachable\n  logged in: yes\n  active device: no\n')
  f.run()
  assert.equal(await f.actions(), '')
})

test('gives every new process 90 seconds to restore its session', async t => {
  const f = await fixture(t)
  await f.put('now', '189999999\n')
  f.run()
  assert.equal(await f.actions(), '')
  await f.put('now', '190000000\n')
  f.run()
  assert.match(await f.actions(), /try-restart/)
  await f.put('actions', '')
  await f.put('state', state('active', 'b'.repeat(32), 190000000))
  f.run()
  assert.equal(await f.actions(), '')
})

test('leaves stopped, failed (including expired), and starting services alone', async t => {
  const f = await fixture(t)
  for (const active of ['inactive', 'failed', 'activating', 'deactivating']) {
    await f.put('state', state(active))
    f.run()
  }
  assert.equal(await f.actions(), '')
})

test('does not restart first pairing, intentional logout, or an unreachable CLI', async t => {
  const f = await fixture(t)
  for (const events of ['', 'restoring session\n', 'login failed: private-fixture\n']) {
    await f.put('events', events)
    f.run()
  }
  await f.put('events', 'restoring session\nlogin failed: private-fixture\n')
  for (const status of ['', 'soloist: unreachable\n', 'logged in: unknown\n']) {
    await f.put('status', status)
    f.run()
  }
  assert.equal(await f.actions(), '')
})

test('does not race a manual stop, a new process, or runtime replacement', async t => {
  const f = await fixture(t)
  for (const next of [state('inactive'), state('active', 'b'.repeat(32))]) {
    await f.put('next-state', next)
    f.run()
  }
  await rm(`${f.directory}/next-state`)
  f.run(true)
  assert.equal(await f.actions(), '')
})
