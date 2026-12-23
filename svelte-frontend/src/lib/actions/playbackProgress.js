/** Commit discontinuous positions before a later update can enable smoothing. */
export function playbackProgress(node, initial) {
  let previous

  function update(next) {
    const animate = previous && !next.previewing && next.key === previous.key &&
      next.position >= previous.position && next.position - previous.position <= 5 &&
      next.percent >= previous.percent

    node.style.transition = animate ? 'width 1000ms linear' : 'none'
    node.style.width = `${next.percent}%`
    if (!animate) {
      // CSS changes can be coalesced within one frame. Flush the reset with
      // transitions disabled, so a subsequent tick/metadata update cannot
      // animate backwards from the last track's rendered width.
      void node.offsetWidth
    }
    previous = next
  }

  update(initial)
  return { update }
}
