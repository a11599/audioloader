import assert from 'node:assert/strict'
import test from 'node:test'
import { get } from 'svelte/store'

test('polling reports the displayed source so completed takeovers return immediately', async (t) => {
  const { mpd, startPolling, stopPolling } = await import('../src/lib/stores/mpd.js')
  const previousFetch = globalThis.fetch
  const previousWindow = globalThis.window
  const previousState = get(mpd)
  globalThis.window = new EventTarget()
  mpd.set({ ...previousState, source: 'mpd' })
  const sources = []
  let observedSecondPoll
  const secondPoll = new Promise((resolve) => { observedSecondPoll = resolve })
  globalThis.fetch = async (input, options) => {
    const url = new URL(input, 'http://localhost')
    if (url.pathname === '/poll_currentsong') {
      sources.push(url.searchParams.get('source'))
      if (sources.length === 2) {
        observedSecondPoll()
        return new Promise((resolve, reject) => {
          options.signal.addEventListener('abort', () => reject(new DOMException('Aborted', 'AbortError')), { once: true })
        })
      }
      return new Response(JSON.stringify({ source: 'spotify', state: 'play' }))
    }
    return new Response(JSON.stringify({ source: 'mpd', state: 'stop' }))
  }
  let timeout
  t.after(async () => {
    clearTimeout(timeout)
    stopPolling()
    await new Promise((resolve) => setTimeout(resolve, 0))
    globalThis.fetch = previousFetch
    globalThis.window = previousWindow
    mpd.set(previousState)
  })
  startPolling()
  await Promise.race([
    secondPoll,
    new Promise((resolve, reject) => { timeout = setTimeout(() => reject(new Error('Polling did not resume')), 2500) }),
  ])
  assert.deepEqual(sources, ['mpd', 'spotify'])
})

test('track click replaces its folder queue while plus appends one file', async (t) => {
  const { playFile, enqueueFile, enqueueDirectory } = await import('../src/lib/stores/content.js')
  const previousFetch = globalThis.fetch
  t.after(() => { globalThis.fetch = previousFetch })
  const requests = []
  globalThis.fetch = async (input) => {
    requests.push(new URL(input, 'http://localhost'))
    return new Response(JSON.stringify({ source: 'mpd', state: 'play' }))
  }
  const file = 'Artist/Album/02 - Track & title.flac'
  await playFile(file)
  assert.equal(requests[0].pathname, '/play_file')
  assert.equal(requests[0].searchParams.get('file'), file)
  assert.equal(requests[1].pathname, '/currentsong')
  requests.length = 0
  await enqueueFile(file)
  assert.equal(requests[0].pathname, '/addplay')
  assert.equal(requests[0].searchParams.get('file'), file)
  assert.equal(requests[1].pathname, '/currentsong')
  requests.length = 0
  const directory = 'Artist/Album & More'
  await enqueueDirectory(directory)
  assert.equal(requests.length, 1)
  assert.equal(requests[0].pathname, '/queue_add')
  assert.equal(requests[0].searchParams.get('directory'), directory)
})

test('radio playback sends station details and refreshes the now-playing state', async t => {
  const { playStream } = await import('../src/lib/stores/content.js')
  const previousFetch = globalThis.fetch
  t.after(() => { globalThis.fetch = previousFetch })
  const requests = []
  globalThis.fetch = async input => {
    requests.push(new URL(input, 'http://localhost'))
    return new Response(JSON.stringify({ state: 'play' }))
  }
  await playStream({ kind: 'radio', url: 'https://radio.example/live?quality=high&format=mp3', name: 'Radio & More', stationuuid: 'fixture-station', favicon: 'https://radio.example/cover.png' })
  assert.equal(requests[0].pathname, '/addplay')
  assert.equal(requests[0].searchParams.get('stationuuid'), 'fixture-station')
  assert.equal(requests[0].searchParams.get('url'), 'https://radio.example/live?quality=high&format=mp3')
  assert.equal(requests[0].searchParams.get('name'), 'Radio & More')
  assert.equal(requests[1].pathname, '/currentsong')
  assert.equal(requests.length, 2)
})

test('connection state distinguishes server disconnection from MPD errors and recovers', async t => {
  const { mpd, serverConnected, refreshCurrentSong } = await import('../src/lib/stores/mpd.js')
  const previousFetch = globalThis.fetch
  const previousState = get(mpd)
  const previousConnection = get(serverConnected)
  t.after(() => {
    globalThis.fetch = previousFetch
    mpd.set(previousState)
    serverConnected.set(previousConnection)
  })
  globalThis.fetch = async () => { throw new TypeError('Failed to fetch') }
  await refreshCurrentSong()
  assert.equal(get(serverConnected), false)
  globalThis.fetch = async () => new Response('MPD is unavailable', { status: 503 })
  await refreshCurrentSong()
  assert.equal(get(serverConnected), true)
  assert.match(get(mpd).error, /MPD is unavailable/)
  globalThis.fetch = async () => new Response(JSON.stringify({ state: 'stop' }))
  await refreshCurrentSong()
  assert.equal(get(serverConnected), true)
  assert.equal(get(mpd).error, null)
})

test('fixed output ignores volume changes without changing displayed volume', async (t) => {
  const { mpd, setVolume } = await import('../src/lib/stores/mpd.js')
  const previousFetch = globalThis.fetch
  const previousState = get(mpd)
  t.after(() => { globalThis.fetch = previousFetch; mpd.set(previousState) })
  let requests = 0
  globalThis.fetch = async () => { requests++; throw new Error('Unexpected request') }
  mpd.set({ ...previousState, source: 'spotify', volume: 100, volume_fixed: true })
  await setVolume(20)
  assert.equal(requests, 0)
  assert.equal(get(mpd).volume, 100)
})

test('playback controls follow the now-playing source and report rejected commands', async (t) => {
  const { mpd, sendCommand, setVolume } = await import('../src/lib/stores/mpd.js')
  const previousFetch = globalThis.fetch
  const previousState = get(mpd)
  t.after(() => { globalThis.fetch = previousFetch; mpd.set(previousState) })
  const requests = []
  globalThis.fetch = async (input) => {
    const url = new URL(input, 'http://localhost')
    requests.push(url)
    return new Response(JSON.stringify({ source: get(mpd).source, state: 'play', display_title: 'Test song', volume: 42 }))
  }
  mpd.set({ ...previousState, source: 'spotify' })
  for (const command of ['stop', 'pause', 'play', 'prev', 'next']) {
    requests.length = 0
    await sendCommand(command)
    assert.equal(requests[0].pathname, `/${command}`)
    assert.equal(requests[0].searchParams.get('source'), 'spotify')
    assert.equal(requests[1].pathname, '/currentsong')
  }
  requests.length = 0
  await setVolume(42)
  assert.equal(requests[0].pathname, '/volume')
  assert.equal(requests[0].searchParams.get('source'), 'spotify')
  assert.equal(requests[0].searchParams.get('value'), '42')

  mpd.update(state => ({ ...state, source: 'mpd' }))
  requests.length = 0
  await sendCommand('play')
  assert.equal(requests[0].searchParams.get('source'), 'mpd')

  globalThis.fetch = async () => new Response('Spotify command rejected', { status: 502 })
  await sendCommand('next')
  assert.equal(get(mpd).error, 'Spotify command rejected')
})
