// mode: 'auto' follows the system; 'light' / 'dark' are explicit choices.
export const theme = $state({ mode: localStorage.getItem('sova.theme') || 'auto', resolved: 'light' });

const media = window.matchMedia('(prefers-color-scheme: dark)');

function apply() {
  theme.resolved = theme.mode === 'auto' ? (media.matches ? 'dark' : 'light') : theme.mode;
  document.documentElement.dataset.theme = theme.resolved;
  document.querySelector('meta[name=theme-color]')?.setAttribute('content', theme.resolved === 'dark' ? '#11141f' : '#3a3f8f');
}

export function setTheme(mode) {
  theme.mode = mode;
  localStorage.setItem('sova.theme', mode);
  apply();
}

media.addEventListener('change', apply);
apply();

// Reads a CSS custom property (charts need concrete colors).
export function cssVar(name) {
  return getComputedStyle(document.documentElement).getPropertyValue(name).trim();
}
