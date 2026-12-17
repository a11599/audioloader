import { tick } from 'svelte'

/** Restore the scrolling content area after asynchronous views finish loading. */
export function navigationScroll(viewport) {
  let pending = null
  let destroyed = false

  function apply() {
    if (destroyed || pending === null) return
    if (viewport.getAttribute('aria-busy') === 'true' || viewport.querySelector('[aria-busy="true"]')) return
    viewport.scrollTop = pending
    pending = null
  }

  const observer = new MutationObserver(() => { tick().then(apply) })
  observer.observe(viewport, { childList: true, subtree: true, attributes: true, attributeFilter: ['aria-busy'] })
  // User interaction wins over a restoration still waiting on a response.
  const cancel = () => { pending = null }
  const events = ['wheel', 'touchstart', 'pointerdown', 'keydown']
  for (const event of events) viewport.addEventListener(event, cancel, { passive: true })

  return {
    position: () => pending ?? viewport.scrollTop,
    restore(top) {
      pending = Math.max(0, top)
      viewport.scrollTop = 0
      tick().then(apply)
    },
    destroy() {
      destroyed = true
      observer.disconnect()
      for (const event of events) viewport.removeEventListener(event, cancel)
    },
  }
}
