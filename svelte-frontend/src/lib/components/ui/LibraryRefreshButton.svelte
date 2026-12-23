<script>
  import { libraryRefresh } from '../../stores/libraryRefresh.js'
  import { baseName } from '../../stores/ui.js'
  import { focusTrap } from '../../actions/focusTrap.js'

  let { directory = '.' } = $props()
  let open = $state(false)
  let selectedDirectory = $state('.')
  let mode = $state('update')
  let spinning = $state(false)
  let turn = $state(0)
  let error = $state('')
  let busy = $derived($libraryRefresh.running || $libraryRefresh.pending)
  let disabled = $derived(busy || spinning || !$libraryRefresh.known)
  let label = $derived(directory === '.' ? 'library' : baseName(directory))
  let selectedLabel = $derived(selectedDirectory === '.' ? 'library' : baseName(selectedDirectory))

  $effect(() => {
    if (busy) {
      spinning = true
      open = false
    }
  })

  function show() {
    if (disabled) return
    selectedDirectory = directory
    mode = 'update'
    error = ''
    open = true
  }

  async function confirm() {
    open = false
    try {
      await libraryRefresh.refresh(selectedDirectory, mode)
    } catch (cause) {
      error = cause.message || String(cause)
    }
  }

  function rotationEnded() {
    // Each finite animation ends at 360 degrees (the zero orientation).
    // Start another full turn only while MPD still reports background work.
    if (busy) turn++
    else spinning = false
  }
</script>

<svelte:window onkeydown={(event) => { if (event.key === 'Escape') open = false }} />

<button
  type="button"
  class="flex h-6 w-6 shrink-0 items-center justify-center rounded-full text-ink-muted transition-colors hover:text-ink disabled:cursor-default disabled:opacity-60"
  aria-label={busy || spinning ? 'Refreshing media library' : `Refresh ${label}`}
  aria-busy={busy || spinning}
  title={busy || spinning ? 'Refreshing media library' : `Refresh ${label}`}
  {disabled}
  onclick={show}
>
  {#key turn}
    <svg
      class="h-4 w-4"
      class:rotating={spinning}
      onanimationend={rotationEnded}
      viewBox="0 0 24 24"
      fill="none"
      stroke="currentColor"
      stroke-width="2"
      stroke-linecap="round"
      stroke-linejoin="round"
      aria-hidden="true"
    >
      <path d="M20 4v5h-5M4 20v-5h5" />
      <path d="M6.1 7a7 7 0 0 1 11.6-1L20 9M4 15l2.3 3A7 7 0 0 0 17.9 17" />
    </svg>
  {/key}
</button>

{#if error || $libraryRefresh.error}
  <p class="basis-full text-sm text-danger" role="alert">{error || $libraryRefresh.error}</p>
{/if}

{#if open}
  <!-- svelte-ignore a11y_click_events_have_key_events, a11y_no_static_element_interactions -->
  <div
    class="fixed inset-0 z-50 flex items-center justify-center bg-black/80 p-4"
    onclick={(event) => { if (event.target === event.currentTarget) open = false }}
  >
    <div
      class="w-full max-w-sm rounded-2xl border border-surface-600 bg-surface-800 p-5 shadow-xl"
      role="dialog"
      aria-modal="true"
      aria-labelledby="refresh-title"
      use:focusTrap
    >
      <h2 id="refresh-title" class="mb-1 break-words text-lg font-semibold text-ink">Refresh {selectedLabel}?</h2>
      <div class="mb-4 text-xs text-ink-faint">
        Refresh the library if files have changed in your audio folders.
      </div>
      <fieldset class="mb-4">
        <legend class="mb-1 text-xs text-ink-faint">Media files to refresh</legend>
        <div class="flex gap-1 rounded-lg bg-surface-900 p-1">
          {#each [['update', 'New/updated'], ['rescan', 'All']] as [value, text] (value)}
            <button
              type="button"
              aria-pressed={mode === value}
              class="min-h-touch flex-1 rounded-md text-sm font-medium {mode === value ? 'bg-accent-500 text-surface-950' : 'text-ink-muted hover:text-ink'}"
              onclick={() => mode = value}
            >
              {text}
            </button>
          {/each}
        </div>
      </fieldset>
      <div class="mb-4 text-xs text-ink-faint">
        Refresh can take a long time depending on size of the folder/library, media storage speed, etc. The refresh icon will keep rotating while the refresh is running in the background.
      </div>
      <div class="mt-4 flex gap-3">
        <button type="button" class="h-touch min-h-touch flex-1 rounded-lg bg-surface-600 font-medium text-ink hover:bg-surface-700" onclick={() => open = false}>
          Cancel
        </button>
        <button type="button" class="h-touch min-h-touch flex-1 rounded-lg bg-accent-500 font-semibold text-surface-950 hover:bg-accent-400" onclick={confirm}>
          Refresh
        </button>
      </div>
    </div>
  </div>
{/if}

<style>
  .rotating {
    animation: library-refresh-turn 1s linear;
  }

  @keyframes library-refresh-turn {
    from { transform: rotate(0deg); }
    to { transform: rotate(360deg); }
  }
</style>
