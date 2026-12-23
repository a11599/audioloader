import { writable, get } from 'svelte/store'
import { config, apiUrl } from './config.js'
import { responseError } from '../http.js'

const initial = () => ({ running: false, pending: false, known: false, job_id: 0, revision: 0, error: '' })

// One monitor per selected MPD server, shared across views and independent of
// Spotify playback polling. Generation checks discard stale server/job replies.
export function createLibraryRefreshMonitor({ fetcher = (...args) => fetch(...args), schedule = setTimeout, cancel = clearTimeout } = {}) {
  const state = writable(initial())
  let endpoint = '', generation = 0, active = false, timer, controller

  function interrupt() {
    generation++
    cancel(timer)
    controller?.abort()
  }

  function later(delay) {
    cancel(timer)
    if (active) timer = schedule(poll, delay)
  }

  async function poll() {
    if (!active) return
    const token = generation
    controller = new AbortController()
    try {
      const response = await fetcher(endpoint, { cache: 'no-store', signal: controller.signal })
      if (!response.ok) throw await responseError(response, endpoint)
      const data = await response.json()
      if (!active || token !== generation) return
      state.update((old) => ({ ...old, ...data, known: true, error: '',
        revision: old.revision + (old.running && !data.running ? 1 : 0) }))
    } catch (error) {
      if (!active || token !== generation) return
      // A failed poll never means that MPD finished a running scan.
      state.update((old) => ({ ...old, error: error.message || String(error) }))
    } finally {
      if (active && token === generation) later(get(state).running || get(state).error ? 1000 : 5000)
    }
  }

  return {
    subscribe: state.subscribe,
    connect(url) {
      if (active && endpoint === url) return
      interrupt()
      endpoint = url
      active = true
      state.set(initial())
      void poll()
    },
    stop() {
      active = false
      interrupt()
    },
    async refresh(directory, mode) {
      const current = get(state)
      if (!active || !current.known) throw new Error('MPD refresh status is unavailable')
      if (current.running || current.pending) throw new Error('An MPD library refresh is already running')
      interrupt()
      const token = generation
      state.update((old) => ({ ...old, pending: true, error: '' }))
      controller = new AbortController()
      try {
        const response = await fetcher(endpoint, { method: 'POST', headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ directory, mode }), signal: controller.signal })
        if (!response.ok) throw await responseError(response, endpoint)
        const data = await response.json()
        if (!active || token !== generation) return
        state.update((old) => ({ ...old, ...data, pending: false, known: true }))
      } catch (error) {
        if (!active || token !== generation) return
        state.update((old) => ({ ...old, pending: false, error: error.message || String(error) }))
        throw error
      } finally {
        if (active && token === generation) later(1000)
      }
    },
  }
}

export const libraryRefresh = createLibraryRefreshMonitor()

export function startLibraryRefreshPolling() {
  const unsubscribe = config.subscribe((value) => {
    if (value.loaded) libraryRefresh.connect(apiUrl('library_refresh'))
    else libraryRefresh.stop()
  })
  return () => { unsubscribe(); libraryRefresh.stop() }
}
