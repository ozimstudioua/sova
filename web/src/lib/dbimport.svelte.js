import { api, ApiError } from './api.js';
import { begin } from './activity.svelte.js';
import { t } from './i18n.svelte.js';

// Dumps on their way to the server, by database id. They live here, not on
// the page: going to another page of the panel does not stop an upload.
// { name, size, sent, waiting, error, paused }
export const uploads = $state({});
const files = {}; // id -> { file, token, chunk, empty, xhr, stop }

const giveUp = 12; // failures in a row, about two minutes
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));

addEventListener('beforeunload', (e) => {
  if (Object.values(uploads).some((u) => !u.paused)) e.preventDefault();
});

function piece(id, job, from) {
  const body = job.file.slice(from, from + job.chunk);
  return new Promise((resolve, reject) => {
    const xhr = (job.xhr = new XMLHttpRequest());
    xhr.open('PUT', `/api/databases/${id}/import/upload/${job.token}?offset=${from}&size=${job.file.size}`);
    xhr.setRequestHeader('X-Sova', '1');
    xhr.upload.onprogress = (e) => uploads[id] && (uploads[id].sent = from + Math.min(e.loaded, body.size));
    xhr.onload = () => {
      let b = {};
      try {
        b = JSON.parse(xhr.responseText);
      } catch {
        // A proxy's page: the status tells enough.
      }
      if (xhr.status < 300) resolve(b.received);
      else reject(new ApiError(xhr.status, b.error || 'internal', b.message));
    };
    xhr.onerror = xhr.onabort = () => reject(new ApiError(0, 'network'));
    xhr.send(body);
  });
}

// send uploads the rest of a file piece by piece, then starts the import. A
// piece that failed is asked about and sent again from where it broke off.
async function send(id) {
  const job = files[id];
  const u = uploads[id];
  const end = begin(t('now.upload', { n: job.file.name }));
  let fails = 0;
  try {
    let from = u.sent;
    let ask = from > 0;
    while (from < job.file.size) {
      try {
        if (ask) from = (await api.get(`/databases/${id}/import/upload/${job.token}`)).received;
        ask = false;
        if (from < job.file.size) from = await piece(id, job, from);
        u.sent = from;
        u.waiting = false;
        fails = 0;
      } catch (e) {
        if (job.stop) return;
        const final = e.status >= 400 && e.status < 500 && e.status !== 408 && e.status !== 429;
        if (final || ++fails > giveUp) throw e;
        ask = u.waiting = true;
        await sleep(Math.min(15000, 1000 * 2 ** fails));
      }
      if (job.stop) return;
    }
    await api.post(`/databases/${id}/import`, { token: job.token, size: job.file.size, name: job.file.name, empty: job.empty });
    delete uploads[id];
    delete files[id];
  } catch (e) {
    u.error = e;
    u.paused = true;
    u.waiting = false;
  } finally {
    end();
  }
}

export async function start(id, file, empty) {
  const r = await api.post(`/databases/${id}/import/upload`, { size: file.size });
  files[id] = { file, empty, token: r.token, chunk: r.chunk };
  uploads[id] = { name: file.name, size: file.size, sent: 0, waiting: false, error: null, paused: false };
  send(id); // goes on by itself
}

export function resume(id) {
  Object.assign(uploads[id], { error: null, paused: false });
  return send(id);
}

export function stop(id) {
  const job = files[id];
  delete uploads[id];
  delete files[id];
  if (job) {
    job.stop = true;
    job.xhr?.abort();
  }
}
