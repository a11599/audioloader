import { apiUrl } from './stores/config.js'
import { responseError } from './http.js'

export async function requestPower(action) {
  if (!['off', 'reboot'].includes(action)) throw new Error('Unknown power action')
  const url = apiUrl('power', {}, { withPort: false })
  const response = await fetch(url, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ action }),
  })
  if (!response.ok) throw await responseError(response, url)
}
