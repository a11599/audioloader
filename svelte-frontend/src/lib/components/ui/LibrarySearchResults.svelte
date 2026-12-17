<script>
  import { searchFolders } from '../../stores/content.js'
  import MediaCollection from './MediaCollection.svelte'
  import AddToQueueButton from './AddToQueueButton.svelte'
  import EmptyState from './EmptyState.svelte'
  import LoadingSkeleton from './LoadingSkeleton.svelte'

  let { query = '', onopen = () => {} } = $props()
  let found = $state({ dirs: [], files: [] })
  let searching = $state(true)
  let error = $state('')

  // Match the folder browser: three characters, debounce, newest request wins.
  $effect(() => {
    const pattern = query.trim()
    const controller = new AbortController()
    searching = pattern.length >= 3
    error = ''
    found = { dirs: [], files: [] }
    if (pattern.length < 3) return

    const timer = setTimeout(async () => {
      try {
        const result = await searchFolders(pattern, controller.signal)
        if (!controller.signal.aborted) found = result
      } catch (e) {
        if (!controller.signal.aborted) error = `Search failed: ${e.message || e}`
      } finally {
        if (!controller.signal.aborted) searching = false
      }
    }, 300)

    return () => {
      clearTimeout(timer)
      controller.abort()
    }
  })

  function folderOf(file) {
    return file.includes('/') ? file.slice(0, file.lastIndexOf('/')) : '.'
  }
</script>

{#if error}
  <EmptyState tone="error" title="Search failed" message={error} />
{:else if searching}
  <LoadingSkeleton count={4} label="Searching" />
{:else if !found.dirs.length && !found.files.length}
  <EmptyState icon="search" title="Nothing found" message="Try a different search term." />
{:else if found.dirs.length}
  <MediaCollection items={found.dirs} {onopen} />
{:else}
  <ol class="divide-y divide-surface-700 rounded-lg bg-surface-800">
    {#each found.files as file (file.file)}
      <li class="flex min-w-0 items-center gap-3 px-3 py-2 text-sm">
        <button
          type="button"
          class="block min-w-0 flex-1 text-left"
          onclick={() => onopen(folderOf(file.file))}
        >
          <span class="block truncate text-ink">{file.title}</span>
          <span class="block truncate text-xs text-ink-muted">{folderOf(file.file)}</span>
        </button>
        <AddToQueueButton file={file.file} />
      </li>
    {/each}
  </ol>
{/if}
