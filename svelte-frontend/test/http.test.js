import assert from 'node:assert/strict'
import test from 'node:test'
import { responseError } from '../src/lib/http.js'

test('HTTP errors include endpoint and plain-text server reason without query strings', async () => {
  const error = await responseError(new Response('Failed to list files\n', { status: 500 }), '/ls?directory=Artist&token=private-value')
  assert.equal(error.message, '/ls: HTTP 500 — Failed to list files')
  const html = await responseError(new Response('<html>proxy error</html>', { status: 502, headers: { 'Content-Type': 'text/html' } }), '/poll_currentsong')
  assert.equal(html.message, '/poll_currentsong: HTTP 502')
})

test('folder navigation exposes the failed read endpoint and server response', async (t) => {
  const { fetchDirectory } = await import('../src/lib/stores/content.js')
  const previousFetch = globalThis.fetch
  t.after(() => { globalThis.fetch = previousFetch })
  globalThis.fetch = async () => new Response('Failed to list files\n', { status: 500 })
  await assert.rejects(fetchDirectory('Artist'), { message: '/ls: HTTP 500 — Failed to list files' })
})
