// Converts what people type ("Сайт.укр", "https://Example.com/path") into the
// lowercase ASCII host name the server works with.
export function toAsciiHost(input) {
  let v = (input || '').trim();
  if (!v) return '';
  v = v.replace(/^[a-z]+:\/\//i, '').split(/[/?#]/)[0].replace(/\.$/, '');
  try {
    return new URL('http://' + v).hostname;
  } catch {
    return v.toLowerCase();
  }
}

export function ownerFromDomain(domain) {
  let base = domain.replaceAll('.', '_').replace(/[^a-z0-9_]/g, '_');
  if (base.length > 27) base = base.slice(0, 27).replace(/_+$/, '');
  if (!base || /^[0-9]/.test(base)) base = 'u' + base;
  return base + '_usr';
}
