// The panel's name, logo and colour, set by the admin (Branding page).
export const brand = $state({ name: 'SOVA', color: '', logo: '', clean: false });

const hex = (n) => n.toString(16).padStart(2, '0');
function rgb(c) {
  const n = parseInt(c.slice(1), 16);
  return [(n >> 16) & 255, (n >> 8) & 255, n & 255];
}
function mix(a, b, t) {
  const x = rgb(a), y = rgb(b);
  return '#' + x.map((v, i) => hex(Math.round(v + (y[i] - v) * t))).join('');
}
function luminance(c) {
  const [r, g, b] = rgb(c).map((v) => {
    v /= 255;
    return v <= 0.03928 ? v / 12.92 : ((v + 0.055) / 1.055) ** 2.4;
  });
  return 0.2126 * r + 0.7152 * g + 0.0722 * b;
}

// brandTokens derives the four brand tokens of each theme from one colour.
export function brandTokens(c) {
  if (!/^#[0-9a-f]{6}$/.test(c)) return null;
  // Light: the colour itself, darkened when white text would not read on it.
  let light = c;
  for (let i = 0; i < 8 && luminance(light) > 0.18; i++) light = mix(light, '#000000', 0.15);
  // Dark: lighter, so it stands out on the night ground.
  let dark = c;
  for (let i = 0; i < 8 && luminance(dark) < 0.3; i++) dark = mix(dark, '#ffffff', 0.15);
  return {
    light: { '--brand': light, '--brand-hover': mix(light, '#000000', 0.15), '--brand-ink': '#ffffff', '--brand-soft': mix(light, '#ffffff', 0.88), '--brand-deep': mix(light, '#0b0d1c', 0.4) },
    dark: { '--brand': dark, '--brand-hover': mix(dark, '#ffffff', 0.15), '--brand-ink': '#11141f', '--brand-soft': mix(dark, '#11141f', 0.8), '--brand-deep': mix(c, '#0b0d1c', 0.55) },
  };
}

const decl = (o) => Object.entries(o).map(([k, v]) => `${k}:${v}`).join(';');

export function brandCSS(c) {
  const tk = brandTokens(c);
  return tk ? `:root{${decl(tk.light)}}\n:root[data-theme='dark']{${decl(tk.dark)}}` : '';
}

// brandStyle is an inline style with the tokens of one theme (previews).
export function brandStyle(c, dark) {
  const tk = brandTokens(c);
  return tk ? decl(dark ? tk.dark : tk.light) : '';
}

export function applyBrand(b) {
  brand.name = b?.name || 'SOVA';
  brand.color = b?.color || '';
  brand.logo = b?.logo || '';
  brand.clean = !!b?.clean;
  let style = document.getElementById('brand-css');
  if (!style) {
    style = document.createElement('style');
    style.id = 'brand-css';
    document.head.append(style);
  }
  style.textContent = brandCSS(brand.color);
  const icon = document.querySelector('link[rel=icon]');
  if (icon) {
    icon.dataset.orig ||= icon.getAttribute('href');
    icon.setAttribute('href', brand.logo || icon.dataset.orig);
    if (brand.logo) icon.removeAttribute('type');
  }
}
