import assert from 'node:assert/strict'
import test from 'node:test'
import { get } from 'svelte/store'

const json = (value) => new Response(JSON.stringify(value), { headers: { 'Content-Type': 'application/json' } })
const flush = () => new Promise(resolve => setImmediate(resolve))

function clock() {
  const tasks = new Map()
  let id = 0
  return {
    tasks,
    schedule(callback, delay) { tasks.set(++id, { callback, delay }); return id },
    cancel(key) { tasks.delete(key) },
    async tick() {
      const [key, task] = tasks.entries().next().value
      tasks.delete(key)
      await task.callback()
      await flush()
    },
  }
}

test('library refresh starts scoped background jobs and announces completion only once', async () => {
  const { createLibraryRefreshMonitor } = await import('../src/lib/stores/libraryRefresh.js')
  const timer = clock(), requests = []
  let scanning = false
  const monitor = createLibraryRefreshMonitor({ ...timer, fetcher: async (url, options) => {
    requests.push({ url, options })
    if (options.method === 'POST') scanning = true
    return json({ running: scanning, job_id: scanning ? 41 : 0 })
  } })
  monitor.connect('/library_refresh?mpd_server=audio-server%3A6600')
  await flush()
  assert.equal(get(monitor).known, true)
  const pending = monitor.refresh('Artist/Album', 'rescan')
  assert.equal(get(monitor).pending, true)
  await pending
  assert.deepEqual(JSON.parse(requests.at(-1).options.body), { directory: 'Artist/Album', mode: 'rescan' })
  assert.equal(get(monitor).running, true)
  assert.equal([...timer.tasks.values()][0].delay, 1000)
  await assert.rejects(monitor.refresh('.', 'update'), /already running/)
  await timer.tick()
  assert.equal(get(monitor).revision, 0)
  scanning = false
  await timer.tick()
  assert.equal(get(monitor).revision, 1)
  assert.equal(get(monitor).running, false)
  assert.equal([...timer.tasks.values()][0].delay, 5000)
  await timer.tick()
  assert.equal(get(monitor).revision, 1)
  monitor.stop()
  assert.equal(timer.tasks.size, 0)
})

test('library refresh keeps a scan running through failed polls and retries', async () => {
  const { createLibraryRefreshMonitor } = await import('../src/lib/stores/libraryRefresh.js')
  const timer = clock()
  let fail = false, scanning = true
  const monitor = createLibraryRefreshMonitor({ ...timer, fetcher: async () => {
    if (fail) throw new Error('Connection interrupted')
    return json({ running: scanning, job_id: scanning ? 5 : 0 })
  } })
  monitor.connect('/library_refresh')
  await flush()
  fail = true
  await timer.tick()
  assert.equal(get(monitor).running, true)
  assert.match(get(monitor).error, /interrupted/)
  fail = false
  scanning = false
  await timer.tick()
  assert.equal(get(monitor).running, false)
  assert.equal(get(monitor).error, '')
  monitor.stop()
})

test('library refresh ignores replies from an old MPD server', async () => {
  const { createLibraryRefreshMonitor } = await import('../src/lib/stores/libraryRefresh.js')
  const timer = clock()
  let resolveOld
  const monitor = createLibraryRefreshMonitor({ ...timer, fetcher: (url) => url === '/old'
    ? new Promise(resolve => { resolveOld = resolve }) : Promise.resolve(json({ running: false, job_id: 0 })) })
  monitor.connect('/old')
  monitor.connect('/new')
  await flush()
  resolveOld(json({ running: true, job_id: 41 }))
  await flush()
  assert.equal(get(monitor).running, false)
  assert.equal(get(monitor).known, true)
  assert.equal(timer.tasks.size, 1)
  monitor.stop()
})

test('a stale idle poll cannot overwrite a newly accepted scan', async () => {
  const { createLibraryRefreshMonitor } = await import('../src/lib/stores/libraryRefresh.js')
  const timer = clock()
  let hold = false, resolvePoll
  const monitor = createLibraryRefreshMonitor({ ...timer, fetcher: async (_url, options) => {
    if (options.method === 'POST') return json({ running: true, job_id: 9 })
    if (hold) return new Promise(resolve => { resolvePoll = resolve })
    return json({ running: false, job_id: 0 })
  } })
  monitor.connect('/library_refresh')
  await flush()
  hold = true
  const poll = timer.tick()
  await flush()
  await monitor.refresh('.', 'update')
  resolvePoll(json({ running: false, job_id: 0 }))
  await poll
  assert.equal(get(monitor).running, true)
  assert.equal(get(monitor).job_id, 9)
  monitor.stop()
})
