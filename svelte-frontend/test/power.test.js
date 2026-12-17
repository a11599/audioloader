import assert from 'node:assert/strict'
import test from 'node:test'

test('power buttons request host actions using JSON POST without an MPD target', async t => {
  const { requestPower } = await import('../src/lib/power.js')
  const previous = globalThis.fetch
  t.after(() => { globalThis.fetch = previous })
  const requests = []
  globalThis.fetch = async (input, options) => {
    requests.push({ url: new URL(input, 'http://localhost'), options })
    return new Response('{}', { status: 202 })
  }
  for (const action of ['off', 'reboot']) {
    await requestPower(action)
    const request = requests.at(-1)
    assert.equal(request.url.pathname, '/power')
    assert.equal(request.url.searchParams.has('mpd_server'), false)
    assert.equal(request.options.method, 'POST')
    assert.equal(request.options.headers['Content-Type'], 'application/json')
    assert.deepEqual(JSON.parse(request.options.body), { action })
  }
  await assert.rejects(requestPower('unknown'), /Unknown power action/)
  await assert.rejects(requestPower('sleep'), /Unknown power action/)
  assert.equal(requests.length, 2)
})

test('power errors include the server response for the popup', async t => {
  const { requestPower } = await import('../src/lib/power.js')
  const previous = globalThis.fetch
  t.after(() => { globalThis.fetch = previous })
  globalThis.fetch = async () => new Response('Power action failed; check service logs and systemctl permissions', { status: 503 })
  await assert.rejects(requestPower('reboot'), /HTTP 503.*systemctl permissions/)
})
