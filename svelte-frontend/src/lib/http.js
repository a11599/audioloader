/** Give read failures enough context to identify the endpoint and server cause. */
export async function responseError(response, url) {
  const endpoint = new URL(url, 'http://localhost').pathname
  let detail = ''
  if (response.headers.get('content-type')?.startsWith('text/plain')) {
    try {
      detail = (await response.text()).trim().replace(/\s+/g, ' ').slice(0, 200)
    } catch {
      // The HTTP status still identifies the failure if the body is unavailable.
    }
  }
  return new Error(`${endpoint}: HTTP ${response.status}${detail ? ` — ${detail}` : ''}`)
}
