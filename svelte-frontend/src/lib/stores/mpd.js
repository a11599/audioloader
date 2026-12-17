import { writable, get } from 'svelte/store'
import { config, apiUrl } from './config.js'
import { responseError } from '../http.js'

// MPD playback state store. Data shape and polling rules: MPD_API_MAPPING.md §2.3.

// The server's /poll_currentsong returns on the next MPD idle event (or after 60 s), so this only
// guards against a hot loop when the server answers immediately (duplicate poll / capacity reached).
const POLL_MIN_DELTA = 1000 // min ms between poll starts
const RETRY_DELAYS = [1000, 2000, 4000, 8000] // reconnect backoff; the last value repeats
const STALE_POLL_MS = 60000 // re-poll if last poll started longer ago than this
const FOCUS_STALE_MS = 30000 // on window focus, re-poll if older than this

const initial = {
  source: 'mpd',
  albumart: '',
  radio_name: '',
  radio_song: '',
  state: 'stop',
  active: false,
  title: 'not playing',
  display_title: 'not playing',
  display_title_top: '',
  next_state: null,
  next_title: '',
  next_icon: '',
  elapsed: 0,
  duration: 0,
  consume: false,
  volume: null, // 0-100, or null when MPD has no mixer
  volume_fixed: false,
  outputs: [],
  snapcast_clients: [],
  error: null,
}

export const mpd = writable({ ...initial })
// Transport connectivity is separate from MPD/command errors: a rejected
// request still means the web server is reachable.
export const serverConnected = writable(true)

let running = false
let pollInFlight = false
let lastPollStarted = 0
let timer = null
let retryTimeout = null
let abortController = null
let failures = 0
let snapshotRetry = null

function retryDelay() {
  return RETRY_DELAYS[Math.min(Math.max(failures - 1, 0), RETRY_DELAYS.length - 1)]
}

/** MPD sends numbers as strings; normalise the ones the UI computes with. */
function normalise(data) {
  const num = (v) => {
    const n = parseFloat(v)
    return Number.isFinite(n) ? n : 0
  }
  return {
    ...initial,
    ...data,
    elapsed: num(data.elapsed),
    duration: num(data.duration),
    // MPD sends consume as "0"/"1"; parse it before testing its truth value.
    consume: data.consume === '1' || data.consume === 1 || data.consume === true,
    volume: normaliseVolume(data.volume),
    outputs: data.outputs || [],
    snapcast_clients: data.snapcast_clients || [],
    error: null,
  }
}

/** MPD omits `volume` (newer) or sends -1 (older) when there is no mixer. */
function normaliseVolume(v) {
  const n = parseInt(v, 10)
  return Number.isFinite(n) && n >= 0 ? Math.min(100, n) : null
}

function applyState(data) {
  failures = 0
  clearTimeout(snapshotRetry)
  mpd.set(normalise(data))
}

async function fetchJson(endpoint, signal) {
  const params = endpoint === 'poll_currentsong' ? { source: get(mpd).source } : {}
  const url = apiUrl(endpoint, params)
  let res
  try {
    res = await fetch(url, { signal })
  } catch (error) {
    if (error.name !== 'AbortError') serverConnected.set(false)
    throw error
  }
  serverConnected.set(true)
  if (!res.ok) throw await responseError(res, url)
  return res.json()
}

/** One-off snapshot (/currentsong). */
export async function refreshCurrentSong() {
  try {
    applyState(await fetchJson('currentsong'))
  } catch (e) {
    mpd.update((s) => ({ ...s, error: e.message || String(e) }))
    // Keep trying with backoff even if the long poll is still hanging.
    failures++
    clearTimeout(snapshotRetry)
    if (running) snapshotRetry = setTimeout(refreshCurrentSong, retryDelay())
  }
}

function wait(ms) {
  return new Promise((resolve) => {
    retryTimeout = setTimeout(resolve, ms)
  })
}

/** Long-poll loop (/poll_currentsong). Restarts itself after each response. */
async function pollLoop() {
  if (!running || pollInFlight) return
  pollInFlight = true
  try {
    while (running) {
      const sinceLast = Date.now() - lastPollStarted
      if (sinceLast < POLL_MIN_DELTA) await wait(POLL_MIN_DELTA - sinceLast)
      if (!running) break
      lastPollStarted = Date.now()
      abortController = new AbortController()
      try {
        applyState(await fetchJson('poll_currentsong', abortController.signal))
      } catch (e) {
        if (!running) break
        mpd.update((s) => ({ ...s, error: e.message || String(e) }))
        failures++
        lastPollStarted = 0 // don't add the 20 s poll spacing on top of the backoff
        // Also probe with a quick snapshot: it clears the banner as soon as the server answers,
        // instead of waiting for the next (possibly minutes-long) poll to return.
        clearTimeout(snapshotRetry)
        snapshotRetry = setTimeout(refreshCurrentSong, retryDelay())
        await wait(retryDelay())
      }
    }
  } finally {
    pollInFlight = false
  }
}

function onTick() {
  // Advance the elapsed timer locally while playing.
  mpd.update((s) => (s.state === 'play' ? { ...s, elapsed: s.elapsed + 1 } : s))
  // Watchdog: the long poll should have restarted within a minute.
  if (running && !pollInFlight && Date.now() - lastPollStarted > STALE_POLL_MS) pollLoop()
}

function onFocus() {
  if (!running) return
  if (get(mpd).error) {
    failures = 0 // restart the backoff at 1 s
    refreshCurrentSong()
  } else if (Date.now() - lastPollStarted > FOCUS_STALE_MS) {
    refreshCurrentSong()
  }
}

/** Start the snapshot + long-poll loop and the 1s elapsed ticker. Idempotent. */
export function startPolling() {
  if (running) return
  running = true
  refreshCurrentSong()
  pollLoop()
  timer = setInterval(onTick, 1000)
  window.addEventListener('focus', onFocus)
}

export function stopPolling() {
  running = false
  clearInterval(timer)
  clearTimeout(retryTimeout)
  clearTimeout(snapshotRetry)
  if (abortController) abortController.abort()
  window.removeEventListener('focus', onFocus)
}

/**
 * Send a playback command. play | pause | playpause | next | prev | stop.
 * Resets the poll spacing so the next poll isn't delayed, then takes a snapshot.
 */
export async function sendCommand(cmd) {
  lastPollStarted = 0
  try {
    const res = await fetch(apiUrl(cmd, { source: get(mpd).source }))
    if (!res.ok) throw new Error(await res.text() || `HTTP ${res.status}`)
  } catch (e) {
    mpd.update((s) => ({ ...s, error: e.message || String(e) }))
    return
  }
  await refreshCurrentSong()
}

/** Commit one seek to the track captured when dragging began. */
export async function seekTrack(position, target) {
  const state = get(mpd)
  const currentId = state.source === 'spotify' ? state.file : state.songid
  if (state.source !== target.source || state.file !== target.file || currentId !== target.id || get(config).mpd_server !== target.server) {
    throw new Error('The track changed before seeking')
  }
  const url = apiUrl('seek', {
    position, source: target.source, track_id: target.id, file: target.file, mpd_server: target.server,
  })
  const res = await fetch(url)
  if (!res.ok) throw await responseError(res, url)
  await refreshCurrentSong()
}

/** Enable/disable an MPD output. */
export async function toggleOutput(outputid) {
  await fetch(apiUrl('toggleoutput', { output: outputid }))
  await refreshCurrentSong()
}

/** Mute/unmute a Snapcast client. `muted` is the TARGET state. */
export async function toggleSnapcastClient(id, muted) {
  await fetch(apiUrl('togglesnapcastclient', { id, muted: String(muted) }))
  await refreshCurrentSong()
}

/** Set the MPD volume (0-100). Pass `final` on the last call of a drag to also refresh the state. */
export async function setVolume(value, final = true) {
  if (get(mpd).volume_fixed) return
  const v = Math.min(100, Math.max(0, Math.round(value)))
  mpd.update((s) => ({ ...s, volume: v }))
  try {
    const res = await fetch(apiUrl('volume', { value: String(v), source: get(mpd).source }))
    if (!res.ok) throw new Error(await res.text() || `HTTP ${res.status}`)
  } catch (e) {
    mpd.update((s) => ({ ...s, error: e.message || String(e) }))
    return
  }
  if (final) await refreshCurrentSong()
}
