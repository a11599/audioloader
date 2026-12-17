import { derived, get, readable, writable } from 'svelte/store'
import { config, setSetting } from './config.js'
import { navigationScroll } from '../navigationScroll.js'

// Top-level views exposed by the navigation.
export const views = [
  { id: 'folders', label: 'Folders', icon: 'M3 7a2 2 0 0 1 2-2h4l2 2h8a2 2 0 0 1 2 2v8a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2V7z' },
  { id: 'random', label: 'Random', icon: 'M16 3h5v5M4 20 21 3M21 16v5h-5M15 15l6 6M4 4l5 5' },
  { id: 'favorites', label: 'Favorites', icon: 'M12 21s-7-4.6-9.3-9A5.3 5.3 0 0 1 12 6.5 5.3 5.3 0 0 1 21.3 12C19 16.4 12 21 12 21z' },
  { id: 'history', label: 'History', icon: 'M3 12a9 9 0 1 0 3-6.7L3 8M3 3v5h5M12 7v5l3 2' },
  { id: 'queue', label: 'Queue', icon: 'M4 6h16M4 12h10M4 18h7M17 15l4 3-4 3z' },
  { id: 'radio', label: 'Radio', icon: 'M4 9h16a1 1 0 0 1 1 1v9a1 1 0 0 1-1 1H4a1 1 0 0 1-1-1v-9a1 1 0 0 1 1-1zM7 9l10-5M8 14h.01M13 14h5M13 17h5' },
]

export const navigationViews = readable(views)

const validIds = views.map((v) => v.id)

const ls = typeof localStorage !== 'undefined' ? localStorage : null
const savedView = ls?.getItem('last_view')

const navigation = writable({
  view: validIds.includes(savedView) ? savedView : 'history',
  directory: get(config).last_directory || '.',
  historySearch: ls?.getItem('last_search') || '',
  folderSearch: '',
})

export const currentView = derived(navigation, (n) => n.view)
export const currentDirectory = derived(navigation, (n) => n.directory)

navigation.subscribe((n) => {
  ls?.setItem('last_view', n.view)
  ls?.setItem('last_search', n.historySearch)
  if (get(config).last_directory !== n.directory) setSetting('last_directory', n.directory)
})

let stopNavigation
let scroll
let entry
let sequence = 0
const positions = new Map()
const HISTORY_KEY = 'audioloaderNavigation'

function newEntry(index = 0) {
  return { id: `${Date.now()}-${++sequence}`, index, scrollTop: 0 }
}

function readEntry() {
  const saved = window.history.state?.[HISTORY_KEY]
  return saved && typeof saved.id === 'string' && Number.isInteger(saved.index) &&
    Number.isFinite(saved.scrollTop) && saved.scrollTop >= 0 ? saved : null
}

function savePosition() {
  if (!entry || !scroll) return
  entry = { ...entry, scrollTop: scroll.position() }
  positions.set(entry.id, entry.scrollTop)
  // On popstate the browser already selected the destination entry. Keep the
  // departing position in memory without overwriting the destination's state.
  if (readEntry()?.id === entry.id) {
    window.history.replaceState({ ...window.history.state, [HISTORY_KEY]: entry }, '', window.location.href)
  }
}

function locationHash(n) {
  const params = new URLSearchParams()
  if (n.view === 'folders') {
    params.set('dir', n.directory)
    if (n.folderSearch) params.set('q', n.folderSearch)
  } else if (n.view === 'history' && n.historySearch) {
    params.set('q', n.historySearch)
  }
  const query = params.toString()
  return `#/${n.view}${query ? `?${query}` : ''}`
}

function readLocation() {
  const previous = get(navigation)
  const match = window.location.hash.match(/^#\/([^?]+)(?:\?(.*))?$/)
  if (!match || !validIds.includes(match[1])) return previous
  const params = new URLSearchParams(match[2] || '')
  const next = { ...previous, view: match[1] }
  if (next.view === 'folders') {
    next.directory = params.get('dir') || '.'
    next.folderSearch = params.get('q') || ''
  } else if (next.view === 'history') {
    next.historySearch = params.get('q') || ''
  }
  return next
}

function writeLocation(next, replace) {
  const url = new URL(window.location.href)
  url.hash = locationHash(next)
  window.history[replace ? 'replaceState' : 'pushState']({ ...window.history.state, [HISTORY_KEY]: entry }, '', url)
}

function navigate(next, replace = false) {
  const previous = get(navigation)
  if (Object.keys(next).every((key) => next[key] === previous[key])) return
  if (stopNavigation) {
    savePosition()
    if (!replace) entry = newEntry(entry.index + 1)
    writeLocation(next, replace)
  }
  navigation.set(next)
  if (stopNavigation && !replace) scroll?.restore(0)
}

// Typing edits the current entry; opening a result then preserves that search for Back.
function searchStore(key) {
  const store = derived(navigation, (n) => n[key])
  return {
    subscribe: store.subscribe,
    set: (value) => navigate({ ...get(navigation), [key]: value }, true),
  }
}

export const historyQuery = searchStore('historySearch')
export const folderQuery = searchStore('folderSearch')

/** Restore a URL on startup and follow Back/Forward without creating new entries. */
export function startNavigation(viewport) {
  if (stopNavigation) return stopNavigation
  scroll = viewport ? navigationScroll(viewport) : null
  const previousRestoration = window.history.scrollRestoration
  window.history.scrollRestoration = 'manual'
  entry = readEntry() || newEntry()
  navigation.set(readLocation())
  writeLocation(get(navigation), true)
  scroll?.restore(entry.scrollTop)
  const restore = () => {
    let target = readEntry()
    // A history traversal emits both events. Process its scroll change once.
    if (target?.id === entry.id && window.location.hash === locationHash(get(navigation))) return
    savePosition()
    if (!target || target.id === entry.id) target = newEntry(entry.index + 1)
    const top = target.index < entry.index ? positions.get(target.id) ?? target.scrollTop : 0
    entry = { ...target, scrollTop: top }
    navigation.set(readLocation())
    writeLocation(get(navigation), true)
    scroll?.restore(top)
  }
  window.addEventListener('popstate', restore)
  window.addEventListener('hashchange', restore)
  stopNavigation = () => {
    savePosition()
    scroll?.destroy()
    scroll = null
    positions.clear()
    window.history.scrollRestoration = previousRestoration
    window.removeEventListener('popstate', restore)
    window.removeEventListener('hashchange', restore)
    stopNavigation = undefined
  }
  return stopNavigation
}

/** Switch view; ignores ids that aren't a valid view. Choosing History explicitly clears its search. */
export function setView(id) {
  if (!validIds.includes(id)) return
  const next = { ...get(navigation), view: id }
  if (id === 'history') next.historySearch = ''
  navigate(next)
}

/** One history entry for the folder and view change, including search results. */
export function openFolder(directory) {
  navigate({ ...get(navigation), view: 'folders', directory: directory || '.', folderSearch: '' })
}
