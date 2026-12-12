import '@fontsource-variable/onest';
import '@fontsource-variable/unbounded';
import '../app.css';
import { mount } from 'svelte';
import Portal from './Portal.svelte';

mount(Portal, { target: document.getElementById('app') });

// The administrator's own styles, after everything else so they win.
const own = document.createElement('link');
own.rel = 'stylesheet';
own.href = '/custom.css';
document.head.append(own);
