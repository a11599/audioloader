<script>
  import { viewPreference } from '../../stores/ui.js'
  import { playStream } from '../../stores/content.js'
  import StreamItem from './StreamItem.svelte'

  /**
   * items: StreamItem[] (shown in the given order)
   * onremove(item): optional; history lists pass it
   * onplayed(item): called after /addplay succeeded
   */
  let { items = [], onremove, onplayed } = $props()

  let isGrid = $derived($viewPreference === 'grid')
  let status = $state('')

  async function play(item) {
    try {
      await playStream(item)
      status = ''
      onplayed?.(item)
    } catch (e) {
      status = `Could not play: ${e.message || e}`
    }
  }
</script>

{#if status}
  <p class="mb-3 text-sm text-danger" role="alert">{status}</p>
{/if}

<div
  class={isGrid
    ? 'grid grid-cols-2 gap-3 min-[450px]:grid-cols-3 sm:grid-cols-4 md:grid-cols-5 lg:grid-cols-6 xl:grid-cols-8'
    : 'flex flex-col gap-2'}
>
  {#each items as it (it.key)}
    <StreamItem item={it} onplay={play} {onremove} />
  {/each}
</div>
