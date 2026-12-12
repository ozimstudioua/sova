import { api } from './api.js';

// The first-run tour: its state from the server, and the step the
// administrator left it at to open another page ("back to the tour").
export const setup = $state({ data: null, returnTo: sessionStorage.getItem('sova-setup-return') || '' });

export const setupOpen = (d) => !!d && d.steps.some((s) => s.state === 'todo');
export const setupDone = (d) => (d ? d.steps.filter((s) => s.state !== 'todo').length : 0);

export async function loadSetup() {
  try {
    setup.data = await api.get('/setup');
  } catch {
    setup.data = null;
  }
  return setup.data;
}

export async function saveSetup(body) {
  setup.data = await api.put('/setup', body);
  return setup.data;
}

export function leaveTour(step) {
  setup.returnTo = step;
  sessionStorage.setItem('sova-setup-return', step);
}

export function backInTour() {
  setup.returnTo = '';
  sessionStorage.removeItem('sova-setup-return');
}
