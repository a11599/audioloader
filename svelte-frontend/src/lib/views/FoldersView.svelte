<script>
  import { onMount } from 'svelte'
  import { currentDirectory, folderQuery, openFolder } from '../stores/nav.js'
  import { fetchDirectory, loadFavourites, toggleFavourite, favourites, baseName, playFile } from '../stores/content.js'
  import ViewToggle from '../components/ui/ViewToggle.svelte'
  import AddToQueueButton from '../components/ui/AddToQueueButton.svelte'
  import FavouriteButton from '../components/ui/FavouriteButton.svelte'
  import LibraryRefreshButton from '../components/ui/LibraryRefreshButton.svelte'
  import { libraryRefresh } from '../stores/libraryRefresh.js'
  import MediaCollection from '../components/ui/MediaCollection.svelte'
  import EmptyState from '../components/ui/EmptyState.svelte'
  import LoadingSkeleton from '../components/ui/LoadingSkeleton.svelte'
  import LibrarySearchResults from '../components/ui/LibrarySearchResults.svelte'

  let dir = $derived($currentDirectory)
  let dirs = $state([])
  let files = $state([])
  let loading = $state(true)
  let error = $state('')
  let playbackError = $state('')
  let startingTrack = $state(false)
  let reload = $state(0)
  let searchActive = $derived($folderQuery.trim().length >= 3)
  let refreshRevision = $derived($libraryRefresh.revision)

  // Breadcrumb: Music library root, then each path segment.
  let crumbs = $derived.by(() => {
    const out = [{ name: 'Music', dir: '.' }]
    if (dir === '.') return out
    let acc = ''
    for (const part of dir.split('/').filter(Boolean)) {
      acc = acc ? `${acc}/${part}` : part
      out.push({ name: part, dir: acc })
    }
    return out
  })

  function fmt(sec) {
    const s = Math.round(sec)
    const h = Math.floor(s / 3600)
    const m = Math.floor((s % 3600) / 60)
    const ss = String(s % 60).padStart(2, '0')
    return h ? `${h}:${String(m).padStart(2, '0')}:${ss}` : `${m}:${ss}`
  }

  // Follow browser navigation even when Folders stays mounted. Ignore responses
  // from an earlier location if Back/Forward or another click changes it first.
  $effect(() => {
    const target = $currentDirectory
    reload
    refreshRevision
    let stopped = false
    loading = true
    error = ''
    async function load() {
      try {
        const res = await fetchDirectory(target)
        if (stopped) return
        dirs = res.dirs
        files = res.files
      } catch (e) {
        if (!stopped) error = `Could not load "${target}": ${e.message || e}`
      } finally {
        if (!stopped) loading = false
      }
    }
    load()
    return () => { stopped = true }
  })

  async function togglecurrent() {
    try {
      await toggleFavourite(dir)
    } catch (e) {
      error = `Could not update favourite: ${e.message || e}`
    }
  }

  async function playTrack(file) {
    if (startingTrack) return
    startingTrack = true
    playbackError = ''
    try {
      await playFile(file)
    } catch (e) {
      playbackError = `Could not play track: ${e.message || e}`
    } finally {
      startingTrack = false
    }
  }

  onMount(() => {
    loadFavourites().catch(() => {})
  })
</script>

<div class="p-4">
  <div class="mb-3 flex items-center gap-3">
    <input
      type="search"
      bind:value={$folderQuery}
      placeholder="Search folders and tracks (3+ characters)"
      aria-label="Search the music library"
      class="min-w-0 flex-1 h-touch min-h-touch rounded-lg border border-surface-600 bg-surface-800 px-4 text-ink placeholder:text-ink-faint focus:border-accent-500 focus:outline-none"
    />
    <ViewToggle />
  </div>

  {#if searchActive}
    <div class="mb-3 flex items-center justify-between gap-3">
      <h3 class="text-sm font-bold text-accent-400">Search results</h3>
      <button type="button" class="min-h-touch rounded px-3 text-sm text-ink-muted hover:text-ink" onclick={() => folderQuery.set('')}>
        Clear
      </button>
    </div>
    <LibrarySearchResults query={$folderQuery} onopen={openFolder} />
  {:else}
    <nav class="-ml-2 -mr-1 mb-4 flex flex-wrap items-center gap-1 text-sm" aria-label="Breadcrumb">
      {#each crumbs as c, i (c.dir)}
        {#if i > 0}<span class="text-ink-faint">/</span>{/if}
        <button
          type="button"
          class="min-h-touch rounded px-2 {i === crumbs.length - 1 ? 'font-semibold text-accent-400' : 'text-ink-muted hover:text-ink'}"
          onclick={() => openFolder(c.dir)}
        >
          {c.name}
        </button>
      {/each}
      <div class="ml-auto flex items-center gap-2">
        {#if dir !== '.'}
          <FavouriteButton active={$favourites.has(dir)} label={baseName(dir)} ontoggle={togglecurrent} />
        {/if}
        <LibraryRefreshButton directory={dir} />
      </div>
    </nav>

    {#if error}
      <EmptyState tone="error" title="Couldn't load this folder" message={error} actionLabel="Try again" onaction={() => reload++} />
    {:else if loading}
      <LoadingSkeleton count={8} label="Loading folder" />
    {:else}
      {#if dirs.length}
        <MediaCollection items={dirs} onopen={openFolder} />
      {/if}

      {#if files.length}
        {#if !dirs.length && dir !== '.'}
          <div class="mb-4 w-36 [&>div]:!grid-cols-1">
            <MediaCollection items={[{ name: dir, playtime: 0 }]} grouped={false} forceGrid canOpen={false} />
          </div>
        {/if}
        <div class="mt-6"></div>
        {#if playbackError}
          <p class="mb-3 text-sm text-danger" role="alert">{playbackError}</p>
        {/if}
        <ol class="divide-y divide-surface-700 rounded-lg bg-surface-800">
          {#each files as f (f.file)}
            <li class="flex items-center gap-3 px-3 text-sm">
              <button
                type="button"
                class="group flex min-h-touch min-w-0 flex-1 items-center gap-3 py-2 text-left disabled:opacity-60"
                title="Play {f.title}"
                disabled={startingTrack}
                onclick={() => playTrack(f.file)}
              >
                <span class="w-8 shrink-0 text-right text-ink-faint">{f.track}</span>
                <span class="min-w-0 flex-1 truncate text-ink group-hover:text-accent-400">{f.title}</span>
                <span class="shrink-0 text-ink-muted">{f.duration ? fmt(f.duration) : ''}</span>
              </button>
              <AddToQueueButton file={f.file} />
            </li>
          {/each}
        </ol>
      {/if}

      {#if !dirs.length && !files.length}
        <EmptyState icon="folder" title="This folder is empty" message="No albums or tracks were found here." />
      {/if}
    {/if}
  {/if}
</div>
