import assert from 'node:assert/strict'
import test from 'node:test'
import { get } from 'svelte/store'

// Model browser history without fetching the application or external services.
class Browser extends EventTarget {
  entries = []
  index = 0

  constructor(href) {
    super()
    this.reset(href)
    const browser = this
    this.history = {
      scrollRestoration: 'auto',
      get state() { return browser.entries[browser.index].state },
      get length() { return browser.entries.length },
      replaceState(state, unused, url) {
        browser.entries[browser.index] = { url: new URL(url), state }
      },
      pushState(state, unused, url) {
        browser.entries.splice(++browser.index, Infinity, { url: new URL(url), state })
      },
      back() { browser.go(-1) },
      forward() { browser.go(1) },
    }
  }

  get location() { return this.entries[this.index].url }

  reset(href) {
    this.entries = [{ url: new URL(href), state: { existingState: true } }]
    this.index = 0
  }

  go(offset) {
    const next = this.index + offset
    if (next < 0 || next >= this.entries.length) return
    this.index = next
    this.dispatchEvent(new Event('popstate'))
    this.dispatchEvent(new Event('hashchange'))
  }
}

class Viewport extends EventTarget {
  top = 0
  height = 4000
  busy = false
  changed = () => {}

  get scrollTop() { return this.top }
  set scrollTop(top) { this.top = Math.max(0, Math.min(top, this.height - 500)) }
  getAttribute() { return null }
  querySelector() { return this.busy ? {} : null }
  render(height, busy = false) {
    this.height = height
    this.busy = busy
    this.scrollTop = this.top
    this.changed()
  }
}

const rendered = async () => { await Promise.resolve(); await Promise.resolve(); await Promise.resolve() }

test('browser navigation', async (t) => {
  const storage = new Map([['last_view', 'favorites'], ['last_directory', 'Saved folder']])
  globalThis.localStorage = {
    getItem: (key) => storage.get(key) ?? null,
    setItem: (key, value) => storage.set(key, String(value)),
  }
  const browser = new Browser('http://localhost:3400/static/?installation=test')
  globalThis.window = browser
  const previousObserver = globalThis.MutationObserver
  globalThis.MutationObserver = class {
    constructor(callback) { this.callback = callback }
    observe(target) { this.target = target; target.changed = this.callback }
    disconnect() { this.target.changed = () => {} }
  }
  const nav = await import('../src/lib/stores/nav.js')
  let stop = nav.startNavigation()
  t.after(() => {
    stop()
    delete globalThis.window
    delete globalThis.localStorage
    globalThis.MutationObserver = previousObserver
  })

  function reset(hash, viewport) {
    stop()
    browser.reset(`http://localhost:3400/static/?installation=test${hash}`)
    stop = nav.startNavigation(viewport)
  }

  await t.test('initializes the existing entry from saved settings', () => {
    assert.equal(get(nav.currentView), 'favorites')
    assert.equal(get(nav.currentDirectory), 'Saved folder')
    assert.equal(browser.location.hash, '#/favorites')
    assert.equal(browser.history.length, 1)
    assert.equal(browser.location.search, '?installation=test')
    assert.equal(browser.history.state.existingState, true)
    assert.equal(browser.history.state.audioloaderNavigation.scrollTop, 0)
  })

  await t.test('restores view and folder changes in both directions', () => {
    reset('#/folders?dir=.')
    nav.openFolder('Artist')
    nav.openFolder('Artist/Album')
    nav.setView('queue')
    assert.equal(browser.history.length, 4)
    browser.history.back()
    assert.equal(get(nav.currentView), 'folders')
    assert.equal(get(nav.currentDirectory), 'Artist/Album')
    browser.history.back()
    assert.equal(get(nav.currentDirectory), 'Artist')
    assert.equal(storage.get('last_directory'), 'Artist')
    browser.history.forward()
    assert.equal(get(nav.currentDirectory), 'Artist/Album')
    browser.history.forward()
    assert.equal(get(nav.currentView), 'queue')
    assert.equal(browser.history.length, 4)
  })

  await t.test('breadcrumbs and repeated clicks avoid duplicate entries', () => {
    reset('#/folders?dir=Artist%2FAlbum')
    nav.openFolder('Artist/Album')
    nav.setView('folders')
    nav.setView('invalid')
    assert.equal(browser.history.length, 1)
    nav.openFolder('.')
    browser.history.back()
    assert.equal(get(nav.currentDirectory), 'Artist/Album')
    browser.history.forward()
    assert.equal(get(nav.currentDirectory), '.')
  })

  await t.test('returns to History search results without one entry per keystroke', () => {
    reset('#/history')
    nav.historyQuery.set('r')
    nav.historyQuery.set('rock')
    nav.historyQuery.set('rock & roll')
    assert.equal(browser.history.length, 1)
    nav.openFolder('Rock & Roll/Live #1 + café?')
    assert.equal(browser.history.length, 2)
    browser.history.back()
    assert.equal(get(nav.currentView), 'history')
    assert.equal(get(nav.historyQuery), 'rock & roll')
    browser.history.forward()
    assert.equal(get(nav.currentDirectory), 'Rock & Roll/Live #1 + café?')
  })

  await t.test('returns to folder search results even within the same folder', () => {
    reset('#/folders?dir=Artist')
    nav.folderQuery.set('live album')
    nav.openFolder('Artist')
    assert.equal(get(nav.folderQuery), '')
    browser.history.back()
    assert.equal(get(nav.currentDirectory), 'Artist')
    assert.equal(get(nav.folderQuery), 'live album')
    browser.history.forward()
    assert.equal(get(nav.folderQuery), '')
  })

  await t.test('restores a deep link and preserves it when initialized again', () => {
    const directory = 'Artist & Friends/Live #1 + café?'
    const params = new URLSearchParams({ dir: directory, q: 'a+b & café' })
    reset(`#/folders?${params}`)
    assert.equal(get(nav.currentDirectory), directory)
    assert.equal(get(nav.folderQuery), 'a+b & café')
    stop()
    stop = nav.startNavigation()
    assert.equal(get(nav.currentDirectory), directory)
    assert.equal(get(nav.folderQuery), 'a+b & café')
    assert.equal(browser.history.length, 1)
  })

  await t.test('a new navigation after Back discards the old forward branch', () => {
    reset('#/history?q=jazz')
    nav.setView('radio')
    nav.setView('queue')
    browser.history.back()
    nav.setView('favorites')
    browser.history.forward()
    assert.equal(get(nav.currentView), 'favorites')
    browser.history.back()
    assert.equal(get(nav.currentView), 'radio')
    browser.history.back()
    assert.equal(get(nav.historyQuery), 'jazz')
    assert.equal(browser.history.length, 3)
  })

  await t.test('new pages and browser Forward start at the top; Back restores each entry', async () => {
    const viewport = new Viewport()
    reset('#/folders?dir=.', viewport)
    await rendered()
    assert.equal(browser.history.scrollRestoration, 'manual')
    viewport.scrollTop = 850
    nav.openFolder('Artist')
    assert.equal(viewport.scrollTop, 0)
    await rendered()
    viewport.scrollTop = 300
    nav.openFolder('Artist/Album')
    await rendered()
    assert.equal(viewport.scrollTop, 0)
    viewport.scrollTop = 120
    browser.history.back()
    await rendered()
    assert.equal(viewport.scrollTop, 300)
    browser.history.back()
    await rendered()
    assert.equal(viewport.scrollTop, 850)
    browser.history.forward()
    await rendered()
    assert.equal(viewport.scrollTop, 0)
    assert.equal(browser.history.length, 3)
    assert.equal(browser.history.state.existingState, true)
  })

  await t.test('Back waits for asynchronous folder content instead of restoring into placeholders', async () => {
    const viewport = new Viewport()
    reset('#/folders?dir=.', viewport)
    await rendered()
    viewport.scrollTop = 1800
    nav.openFolder('Artist')
    await rendered()
    viewport.render(400, true)
    browser.history.back()
    await rendered()
    assert.equal(viewport.scrollTop, 0)
    viewport.render(4000)
    await rendered()
    assert.equal(viewport.scrollTop, 1800)
  })

  await t.test('repeated visits to the same folder keep independent positions', async () => {
    const viewport = new Viewport()
    reset('#/folders?dir=Artist', viewport)
    await rendered()
    viewport.scrollTop = 700
    nav.setView('queue')
    await rendered()
    viewport.scrollTop = 250
    nav.openFolder('Artist')
    await rendered()
    viewport.scrollTop = 1100
    browser.history.back()
    await rendered()
    assert.equal(viewport.scrollTop, 250)
    browser.history.back()
    await rendered()
    assert.equal(viewport.scrollTop, 700)
  })

  await t.test('typing search and repeated folder clicks preserve the current position', async () => {
    const viewport = new Viewport()
    reset('#/folders?dir=Artist', viewport)
    await rendered()
    viewport.scrollTop = 420
    nav.openFolder('Artist')
    assert.equal(viewport.scrollTop, 420)
    nav.folderQuery.set('live')
    assert.equal(viewport.scrollTop, 420)
    assert.equal(browser.history.length, 1)
    nav.openFolder('Artist/Live')
    await rendered()
    assert.equal(viewport.scrollTop, 0)
    browser.history.back()
    await rendered()
    assert.equal(viewport.scrollTop, 420)
  })

  await t.test('rapid traversal cancels an older pending restoration', async () => {
    const viewport = new Viewport()
    reset('#/folders?dir=.', viewport)
    await rendered()
    viewport.scrollTop = 900
    nav.openFolder('Artist')
    await rendered()
    viewport.render(400, true)
    browser.history.back()
    browser.history.forward()
    viewport.render(4000)
    await rendered()
    assert.equal(viewport.scrollTop, 0)
  })

  await t.test('user scrolling cancels a restoration waiting for content', async () => {
    const viewport = new Viewport()
    reset('#/folders?dir=.', viewport)
    await rendered()
    viewport.scrollTop = 900
    nav.openFolder('Artist')
    await rendered()
    viewport.render(900, true)
    browser.history.back()
    await rendered()
    viewport.dispatchEvent(new Event('wheel'))
    viewport.scrollTop = 120
    viewport.render(4000)
    await rendered()
    assert.equal(viewport.scrollTop, 120)
  })

  await t.test('restarting navigation restores its saved entry and releases native history handling', async () => {
    const viewport = new Viewport()
    reset('#/folders?dir=Artist', viewport)
    await rendered()
    viewport.scrollTop = 650
    stop()
    assert.equal(browser.history.scrollRestoration, 'auto')
    viewport.scrollTop = 0
    stop = nav.startNavigation(viewport)
    await rendered()
    assert.equal(viewport.scrollTop, 650)
  })
})
