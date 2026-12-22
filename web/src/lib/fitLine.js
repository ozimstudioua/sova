// Keeps a text of any length on one line: the letters get smaller until it
// fits its box. The box must take its width from the layout, not the text.
const smallest = 10; // px; below this the end is cut with an ellipsis (CSS)

export function fitLine(node, _text) {
  function fit() {
    node.style.fontSize = '';
    const room = node.clientWidth;
    let size = parseFloat(getComputedStyle(node).fontSize);
    // The second pass is for rounding of the letters' widths.
    for (let i = 0; i < 3 && room && node.scrollWidth > room && size > smallest; i++) {
      size = Math.max(smallest, Math.floor(((size * room) / node.scrollWidth) * 10) / 10);
      node.style.fontSize = size + 'px';
    }
  }
  const watch = new ResizeObserver(fit);
  watch.observe(node);
  document.fonts?.ready.then(fit); // the display font is wider than its stand-in
  return { update: fit, destroy: () => watch.disconnect() };
}
