<script>
  import SnapcastMenu from './SnapcastMenu.svelte'
  import VolumeMenu from './VolumeMenu.svelte'
  import SeekBar from '../ui/SeekBar.svelte'
  import { mpd, sendCommand, seekTrack } from '../../stores/mpd.js'
  import { config, apiUrl } from '../../stores/config.js'

  let isRadio = $derived($mpd.source !== 'spotify' && !!$mpd.radio_name)
  // Radio reconnects on Play and stops outright rather than buffering a pause.
  let command = $derived(isRadio ? ($mpd.active ? 'stop' : 'play') : ($mpd.next_state || 'play'))
  let playing = $derived($mpd.state === 'play')
  let radioSong = $derived.by(() => {
    const song = ($mpd.radio_song || '').trim()
    return song.toLocaleLowerCase() === ($mpd.radio_name || '').trim().toLocaleLowerCase() ? '' : song
  })
  let failedCover = $state('')
  let cover = $derived.by(() => {
    if ($mpd.source === 'spotify') return $mpd.albumart || ''
    if ($mpd.radio_name) return /^https?:\/\//.test($mpd.albumart || '') ? $mpd.albumart : ''
    const file = $mpd.file || ''
    // Library paths are relative to MPD's music directory; streams have URIs.
    if (!$config.loaded || !file || file.startsWith('/') || /^[a-z][a-z0-9+.-]*:/i.test(file)) return ''
    const slash = file.lastIndexOf('/')
    return apiUrl('cover', { directory: slash < 0 ? '.' : file.slice(0, slash) })
  })

  let previewPosition = $state(null)
  let seekTarget = $derived({
    source: $mpd.source,
    file: $mpd.file,
    id: $mpd.source === 'spotify' ? $mpd.file : $mpd.songid,
    server: $config.mpd_server,
  })

  function fmt(seconds) {
    const s = Math.max(0, Math.floor(seconds || 0))
    const h = Math.floor(s / 3600)
    const m = Math.floor((s % 3600) / 60)
    const sec = String(s % 60).padStart(2, '0')
    return h > 0 ? `${h}:${String(m).padStart(2, '0')}:${sec}` : `${m}:${sec}`
  }

  const buttonBase =
    'flex h-touch min-h-touch w-touch min-w-touch shrink-0 items-center justify-center rounded-full transition-colors disabled:opacity-40'
  const btn = `${buttonBase} text-ink hover:bg-surface-700 active:bg-surface-600`
</script>

<section
  aria-label="Now playing"
  class="relative flex min-h-[80px] shrink-0 flex-col border-t border-surface-700 bg-surface-800"
>
  <SeekBar
    elapsed={$mpd.elapsed}
    duration={$mpd.duration}
    active={$mpd.active}
    target={seekTarget}
    onseek={seekTrack}
    bind:preview={previewPosition}
  />

  <div class="flex flex-1 items-center gap-2 px-3 py-1">
    {#if cover && cover !== failedCover}
      <div class="relative h-12 w-12 shrink-0">
        <img
          class="h-full w-full rounded object-cover"
          src={cover}
          alt={$mpd.radio_name ? 'Radio station logo' : 'Album cover'}
          referrerpolicy="no-referrer"
          onerror={(event) => (failedCover = event.currentTarget.getAttribute('src'))}
        />
        {#if $mpd.source === 'spotify'}
          <!-- Spotify mark: Simple Icons (CC0-1.0), https://plainicons.com/icons/simple-icons/spotify -->
          <svg
            class="pointer-events-none absolute left-0 top-0 h-4 w-4 -translate-x-1/2 -translate-y-1/2 rounded-full bg-black shadow ring-1 ring-black/60"
            xmlns="http://www.w3.org/2000/svg"
            viewBox="0 0 24 24"
            fill="#1ED760"
            role="img"
            aria-label="Spotify"
          >
            <path d="M12 0C5.4 0 0 5.4 0 12s5.4 12 12 12s12-5.4 12-12S18.66 0 12 0m5.521 17.34c-.24.359-.66.48-1.021.24c-2.82-1.74-6.36-2.101-10.561-1.141c-.418.122-.779-.179-.899-.539c-.12-.421.18-.78.54-.9c4.56-1.021 8.52-.6 11.64 1.32c.42.18.479.659.301 1.02m1.44-3.3c-.301.42-.841.6-1.262.3c-3.239-1.98-8.159-2.58-11.939-1.38c-.479.12-1.02-.12-1.14-.6s.12-1.021.6-1.141C9.6 9.9 15 10.561 18.72 12.84c.361.181.54.78.241 1.2m.12-3.36C15.24 8.4 8.82 8.16 5.16 9.301c-.6.179-1.2-.181-1.38-.721c-.18-.601.18-1.2.72-1.381c4.26-1.26 11.28-1.02 15.721 1.621c.539.3.719 1.02.419 1.56c-.299.421-1.02.599-1.559.3" />
          </svg>
        {/if}
      </div>
    {:else if $mpd.radio_name}
      <div class="flex h-12 w-12 shrink-0 items-center justify-center rounded bg-surface-700 text-ink-faint" aria-label="Radio station">
        <svg class="h-5 w-5" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
          <path d="M4 9h16v11H4zM8 9l9-6M8 14h.01M8 17h8" />
        </svg>
      </div>
    {/if}
    <!-- Metadata -->
    <div class="min-w-0 flex-1">
      <p class="truncate text-sm font-medium text-ink">{$mpd.display_title || 'not playing'}</p>
      {#if $mpd.radio_name}
        {#if radioSong}
          <p class="truncate text-xs text-ink-muted" title={radioSong}>{radioSong}</p>
        {/if}
        <p class="truncate text-[10px] text-ink-faint" title={$mpd.file}>{$mpd.file}</p>
      {:else}
        <p class="truncate text-xs text-ink-muted">
          {$mpd.display_title_top || '\u00a0'}
        </p>
        {#if $mpd.state === 'stop'}
          <p class="text-[10px] text-ink-faint">Stopped</p>
        {:else if $mpd.active && $mpd.duration > 0}
          <p class="text-[10px] tabular-nums text-ink-faint">
            {fmt(previewPosition ?? $mpd.elapsed)} / {fmt($mpd.duration)}
          </p>
        {/if}
      {/if}
    </div>

    <!-- Controls -->
    <div class="flex shrink-0 items-center">
      <VolumeMenu />
      <SnapcastMenu />
      {#if !isRadio}
        <button type="button" class={btn} onclick={() => sendCommand('prev')} aria-label="Previous">
          <svg class="h-6 w-6" viewBox="0 0 24 24" fill="currentColor" aria-hidden="true">
            <path d="M6 6h2v12H6zM9.5 12 18 18V6z" />
          </svg>
        </button>

        <button type="button" class="{btn} hidden sm:flex" onclick={() => sendCommand('stop')} aria-label="Stop" disabled={!$mpd.active}>
          <svg class="h-6 w-6" viewBox="0 0 24 24" fill="currentColor" aria-hidden="true">
            <path d="M7 7h10v10H7z" />
          </svg>
        </button>
      {/if}

      <button
        type="button"
        class="{buttonBase} bg-accent-500 text-surface-950 hover:bg-accent-400 active:bg-accent-600"
        onclick={() => sendCommand(command)}
        aria-label={command === 'stop' ? 'Stop' : playing ? 'Pause' : 'Play'}
      >
        {#if command === 'stop'}
          <svg class="h-7 w-7" viewBox="0 0 24 24" fill="currentColor" aria-hidden="true">
            <path d="M7 7h10v10H7z" />
          </svg>
        {:else if playing}
          <svg class="h-7 w-7" viewBox="0 0 24 24" fill="currentColor" aria-hidden="true">
            <path d="M6 5h4v14H6zM14 5h4v14h-4z" />
          </svg>
        {:else}
          <svg class="h-7 w-7" viewBox="0 0 24 24" fill="currentColor" aria-hidden="true">
            <path d="M8 5v14l11-7z" />
          </svg>
        {/if}
      </button>

      {#if !isRadio}
        <button type="button" class={btn} onclick={() => sendCommand('next')} aria-label="Next">
          <svg class="h-6 w-6" viewBox="0 0 24 24" fill="currentColor" aria-hidden="true">
            <path d="M16 6h2v12h-2zM6 18l8.5-6L6 6z" />
          </svg>
        </button>
      {/if}
    </div>
  </div>
</section>
