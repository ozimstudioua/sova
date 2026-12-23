import { unlock } from './lock.svelte.js';

// Who is signed in. user === undefined while loading, null when signed out.
export const session = $state({ user: undefined, version: '', ip: '', ip6: '', repo: '', update: '', totpRequired: false, billing: false, pays: false, modules: [], guestCan: {} });

// Signing in where someone was signed in before (a session that ran out)
// starts the page anew: nothing of theirs is left in it.
let before = null;

export function signedOut() {
  if (session.user) before = session.user.id;
  session.user = null;
}

export function signedIn(user) {
  unlock(); // somebody has just typed a password: no accident
  if (before === null) {
    session.user = user;
    return;
  }
  if (before !== user.id) forgetTour();
  location.reload();
}

// The tour's place and "later" are kept for the tab, for one user.
export function forgetTour() {
  sessionStorage.removeItem('sova-setup-return');
  sessionStorage.removeItem('sova-setup-later');
}
