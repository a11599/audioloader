/** Preview a captured pointer gesture; commit exactly once on release. */
export function seekProgress(node, initial) {
  let options = initial
  let gesture = null
  let pending = false
  let destroyed = false

  const enabled = () => !options.disabled && !pending && Number.isFinite(options.duration) && options.duration > 0
  const clamp = (position, duration) => Math.max(0, Math.min(duration, position))
  const fromPointer = (event) => {
    const rect = node.getBoundingClientRect()
    return clamp(((event.clientX - rect.left) / rect.width) * gesture.duration, gesture.duration)
  }

  function release(current) {
    if (current?.pointerId != null && node.hasPointerCapture(current.pointerId)) {
      node.releasePointerCapture(current.pointerId)
    }
  }

  function cancel() {
    const current = gesture
    gesture = null
    release(current)
    options.onPreview(null)
  }

  async function commit(position) {
    const current = gesture
    if (!current || pending) return
    gesture = null
    release(current)
    const callbacks = options
    callbacks.onPreview(position)
    pending = true
    callbacks.onPending?.(true)
    try {
      await callbacks.onCommit(position, current.target)
    } catch (error) {
      if (!destroyed) callbacks.onError?.(error)
    } finally {
      pending = false
      if (!destroyed) {
        callbacks.onPending?.(false)
        callbacks.onPreview(null)
      }
    }
  }

  function down(event) {
    if (!enabled() || gesture || event.button !== 0 || event.isPrimary === false || node.getBoundingClientRect().width <= 0) return
    event.preventDefault()
    node.focus({ preventScroll: true })
    gesture = { pointerId: event.pointerId, duration: options.duration, target: { ...options.target } }
    node.setPointerCapture(event.pointerId)
    options.onPreview(fromPointer(event))
  }

  function move(event) {
    if (gesture?.pointerId === event.pointerId) options.onPreview(fromPointer(event))
  }

  function up(event) {
    if (gesture?.pointerId !== event.pointerId) return
    event.preventDefault()
    commit(fromPointer(event))
  }

  function canceled(event) {
    if (gesture?.pointerId === event.pointerId) cancel()
  }

  // Native range keyboard and accessibility actions follow the same preview /
  // commit path. Pointer defaults are suppressed so they cannot double-commit.
  function input() {
    if (!enabled() || gesture?.pointerId != null) return
    gesture ??= { pointerId: null, duration: options.duration, target: { ...options.target } }
    options.onPreview(clamp(Number(node.value), gesture.duration))
  }

  function change() {
    if (gesture?.pointerId === null) commit(clamp(Number(node.value), gesture.duration))
  }

  const keys = new Set(['ArrowLeft', 'ArrowDown', 'ArrowRight', 'ArrowUp', 'Home', 'End'])
  function keydown(event) {
    if (event.key === 'Escape') { event.preventDefault(); cancel(); return }
    if (!enabled() || !keys.has(event.key) || gesture?.pointerId != null) return
    event.preventDefault()
    gesture ??= { pointerId: null, duration: options.duration, target: { ...options.target } }
    const position = event.key === 'Home' ? 0 : event.key === 'End' ? gesture.duration
      : Number(node.value) + (event.key === 'ArrowLeft' || event.key === 'ArrowDown' ? -5 : 5)
    node.value = String(clamp(position, gesture.duration))
    options.onPreview(Number(node.value))
  }
  function keyup(event) {
    if (keys.has(event.key) && gesture?.pointerId === null) commit(Number(node.value))
  }

  // Some browsers also move a native range thumb through touch defaults after
  // pointer events. Suppress that second value calculation during our gesture.
  function touch(event) {
    if (gesture?.pointerId != null) event.preventDefault()
  }

  const listeners = { pointerdown: down, pointermove: move, pointerup: up, pointercancel: canceled, lostpointercapture: canceled, input, change, keydown, keyup }
  for (const [type, handler] of Object.entries(listeners)) node.addEventListener(type, handler)
  node.addEventListener('touchstart', touch, { passive: false })
  node.addEventListener('touchmove', touch, { passive: false })

  return {
    update(next) {
      if (next.key !== options.key || next.disabled) cancel()
      options = next
    },
    destroy() {
      destroyed = true
      cancel()
      for (const [type, handler] of Object.entries(listeners)) node.removeEventListener(type, handler)
      node.removeEventListener('touchstart', touch)
      node.removeEventListener('touchmove', touch)
    },
  }
}
