import assert from 'node:assert/strict'
import test from 'node:test'
import { get } from 'svelte/store'
import { seekProgress } from '../src/lib/actions/seekProgress.js'

class Range extends EventTarget {
  value = '0'
  captured = new Set()
  getBoundingClientRect() { return { left: 100, width: 200 } }
  focus() {}
  setPointerCapture(id) { this.captured.add(id) }
  hasPointerCapture(id) { return this.captured.has(id) }
  releasePointerCapture(id) { this.captured.delete(id) }
  pointer(type, x, extra = {}) {
    const event = new Event(type, { cancelable: true })
    Object.assign(event, { clientX: x, pointerId: 1, button: 0, isPrimary: true, ...extra })
    this.dispatchEvent(event)
  }
}

test('drag previews immediately and commits once on release, including outside the bar', async () => {
  const node = new Range()
  const previews = [], commits = []
  let finish
  const options = {
    key: 'mpd:73', duration: 100, target: { id: '73', source: 'mpd' },
    onPreview: (value) => previews.push(value),
    onCommit: (position, target) => { commits.push({ position, target }); return new Promise((resolve) => { finish = resolve }) },
  }
  const action = seekProgress(node, options)
  node.pointer('pointerdown', 150)
  assert.equal(previews.at(-1), 25)
  assert(node.hasPointerCapture(1))
  const nativeTouch = new Event('touchstart', { cancelable: true })
  node.dispatchEvent(nativeTouch)
  assert(nativeTouch.defaultPrevented, 'native range touch handling must not override pointer preview')
  node.pointer('pointermove', 250)
  assert.equal(previews.at(-1), 75)
  assert.equal(commits.length, 0)
  node.pointer('pointerup', 400)
  assert.equal(previews.at(-1), 100)
  assert.deepEqual(commits, [{ position: 100, target: options.target }])
  assert(!node.hasPointerCapture(1))
  node.dispatchEvent(new Event('change'))
  assert.equal(commits.length, 1)
  finish()
  await new Promise((resolve) => setTimeout(resolve, 0))
  assert.equal(previews.at(-1), null)
  action.destroy()
})

test('touch cancel, lost capture, track changes, and secondary pointers never commit', () => {
  for (const reason of ['pointercancel', 'lostpointercapture', 'track change']) {
    const node = new Range()
    const commits = [], previews = []
    const options = { key: 'old', duration: 100, target: { id: 'old' }, onPreview: (value) => previews.push(value), onCommit: (...args) => commits.push(args) }
    const action = seekProgress(node, options)
    node.pointer('pointerdown', 0)
    assert.equal(previews.at(-1), 0)
    node.pointer('pointermove', 300, { pointerId: 2, isPrimary: false })
    assert.equal(previews.at(-1), 0)
    if (reason === 'track change') action.update({ ...options, key: 'new', target: { id: 'new' } })
    else node.pointer(reason, 200)
    node.pointer('pointerup', 200)
    assert.equal(previews.at(-1), null)
    assert.equal(commits.length, 0)
    action.destroy()
  }
})

test('keyboard range actions commit, disabled and right-button gestures do not', async () => {
  const node = new Range(), commits = []
  const options = { key: 'track', duration: 100, target: {}, onPreview() {}, onCommit: (position) => commits.push(position) }
  const action = seekProgress(node, options)
  node.pointer('pointerdown', 200, { button: 2 })
  node.pointer('pointerup', 200, { button: 2 })
  assert.equal(commits.length, 0)
  node.value = '30'
  node.dispatchEvent(new Event('input'))
  assert.equal(commits.length, 0)
  node.dispatchEvent(new Event('change'))
  await new Promise((resolve) => setTimeout(resolve, 0))
  assert.deepEqual(commits, [30])
  action.update({ ...options, disabled: true })
  node.pointer('pointerdown', 200)
  node.pointer('pointerup', 200)
  assert.deepEqual(commits, [30])
  action.destroy()
})

test('arrow keys preview five-second steps until release, Escape cancels', async () => {
  const node = new Range(), commits = [], previews = []
  node.value = '10'
  const action = seekProgress(node, { key: 'track', duration: 100, target: {}, onPreview: (value) => previews.push(value), onCommit: (position) => commits.push(position) })
  const key = (type, value) => { const event = new Event(type, { cancelable: true }); Object.assign(event, { key: value }); node.dispatchEvent(event) }
  key('keydown', 'ArrowRight')
  key('keydown', 'ArrowRight')
  assert.equal(previews.at(-1), 20)
  assert.equal(commits.length, 0)
  key('keyup', 'ArrowRight')
  await new Promise((resolve) => setTimeout(resolve, 0))
  assert.deepEqual(commits, [20])
  key('keydown', 'End')
  assert.equal(previews.at(-1), 100)
  key('keydown', 'Escape')
  key('keyup', 'End')
  assert.deepEqual(commits, [20])
  assert.equal(previews.at(-1), null)
  action.destroy()
})

test('seek commits target the captured track and reject a changed source before sending', async (t) => {
  const { mpd, seekTrack } = await import('../src/lib/stores/mpd.js')
  const { config } = await import('../src/lib/stores/config.js')
  const previousFetch = globalThis.fetch, previousState = get(mpd)
  t.after(() => { globalThis.fetch = previousFetch; mpd.set(previousState) })
  const target = { source: 'mpd', file: 'Artist/Track & title.flac', id: '73', server: get(config).mpd_server }
  mpd.set({ ...previousState, source: target.source, file: target.file, songid: target.id })
  const requests = []
  globalThis.fetch = async (input) => {
    requests.push(new URL(input, 'http://localhost'))
    return new Response(JSON.stringify({ source: 'mpd', file: target.file, songid: target.id, elapsed: 30.5 }))
  }
  await seekTrack(30.5, target)
  assert.equal(requests.length, 2)
  assert.equal(requests[0].pathname, '/seek')
  assert.equal(requests[0].searchParams.get('position'), '30.5')
  assert.equal(requests[0].searchParams.get('file'), target.file)
  assert.equal(requests[0].searchParams.get('track_id'), '73')
  assert.equal(requests[1].pathname, '/currentsong')
  mpd.update((state) => ({ ...state, source: 'spotify' }))
  await assert.rejects(seekTrack(50, target), /track changed/)
  assert.equal(requests.length, 2)
})
