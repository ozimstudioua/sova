import { signedOut } from './session.svelte.js';
import { begin, counts } from './activity.svelte.js';

// The panel's version when this page loaded: a different one in a later
// response means the panel was updated and this page runs old code.
export const build = ({ version: '', stale: false });

export class ApiError extends Error {
  constructor(status, code, message) {
    super(message || code);
    this.status = status;
    this.code = code;
  }
}

async function request(method, path, body, signal) {
  if (!counts(method, path)) return send(method, path, body, signal);
  const end = begin();
  try {
    return await send(method, path, body, signal);
  } finally {
    end();
  }
}

async function send(method, path, body, signal) {
  const opts = { method, signal, headers: { 'X-Sova': '1' }, credentials: 'same-origin' };
  if (body !== undefined) {
    opts.headers['Content-Type'] = 'application/json';
    opts.body = JSON.stringify(body);
  }
  let res;
  try {
    res = await fetch('/api' + path, opts);
  } catch {
    throw new ApiError(0, 'network');
  }
  const v = res.headers.get('X-Sova-Version');
  if (v) {
    if (!build.version) build.version = v;
    else if (v !== build.version && !build.stale) {
      build.stale = true;
      window.dispatchEvent(new Event('sova-stale'));
    }
  }
  let data = null;
  let text;
  try {
    text = await res.text();
  } catch {
    throw new ApiError(0, 'network');
  }
  if (text) {
    try {
      data = JSON.parse(text);
    } catch {
      // A broken answer is not a success, even with a 200: an empty body
      // is the only answer without data.
      if (res.ok) throw new ApiError(res.status, 'bad_response');
      data = null;
    }
  }
  if (!res.ok) {
    if (res.status === 401 && !path.startsWith('/auth/')) signedOut();
    throw new ApiError(res.status, data?.error || 'internal', data?.message);
  }
  return data;
}

export const api = {
  get: (p, { signal } = {}) => request('GET', p, undefined, signal),
  post: (p, b = {}) => request('POST', p, b),
  patch: (p, b = {}) => request('PATCH', p, b),
  put: (p, b = {}) => request('PUT', p, b),
  del: (p) => request('DELETE', p),
};
