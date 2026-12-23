<script>
  import { seekProgress } from '../../actions/seekProgress.js'
  import { playbackProgress } from '../../actions/playbackProgress.js'

  let { elapsed = 0, duration = 0, active = false, target, onseek, preview = $bindable(null) } = $props()
  let pending = $state(false)
  let error = $state('')
  let pointerFocus = $state(false)
  let disabled = $derived(!active || !Number.isFinite(duration) || duration <= 0 || !target.file)
  let key = $derived(`${target.server}|${target.source}|${target.id ?? ''}|${target.file || ''}`)
  let value = $derived(Math.max(0, Math.min(duration, preview ?? elapsed)))
  let percent = $derived(duration > 0 ? (value / duration) * 100 : 0)

  function fmt(seconds) {
    const value = Math.max(0, Math.floor(seconds || 0))
    return `${Math.floor(value / 60)}:${String(value % 60).padStart(2, '0')}`
  }
</script>

<div class="relative h-1 w-full shrink-0 bg-surface-600 {pointerFocus ? '' : 'focus-within:ring-2 focus-within:ring-accent-400'}">
  {#key key}
    <div
      class="h-full bg-accent-400"
      use:playbackProgress={{ key, position: value, percent, previewing: preview !== null }}
    ></div>
  {/key}
  <input
    type="range"
    min="0"
    max={Math.max(duration, 0.001)}
    step="0.001"
    {value}
    {disabled}
    aria-label="Seek track"
    aria-valuetext={`${fmt(value)} of ${fmt(duration)}`}
    aria-busy={pending}
    onpointerdown={() => pointerFocus = true}
    onkeydown={() => pointerFocus = false}
    onblur={() => pointerFocus = false}
    class="absolute inset-x-0 -top-2.5 z-20 m-0 h-6 w-full touch-none cursor-pointer opacity-0 disabled:cursor-default"
    use:seekProgress={{
      key, target, duration, disabled,
      onPreview: (position) => { preview = position; if (position !== null) error = '' },
      onPending: (value) => (pending = value),
      onCommit: onseek,
      onError: (cause) => (error = `Could not seek: ${cause.message || cause}`),
    }}
  />
  {#if error}
    <p class="absolute bottom-full left-2 right-2 z-30 mb-2 rounded-lg bg-surface-900 px-3 py-2 text-sm text-danger shadow" role="alert">{error}</p>
  {/if}
</div>
