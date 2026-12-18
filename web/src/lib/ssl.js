import { api } from './api.js';

// Asks for the certificate again, with the names and the check of the last try.
export async function retrySSL(id) {
  const d = await api.get(`/sites/${id}/ssl`);
  const c = d.certificate;
  await api.post(`/sites/${id}/ssl/letsencrypt`, { names: c?.names?.length ? c.names : d.names, challenge: c?.challenge || 'http' });
}
