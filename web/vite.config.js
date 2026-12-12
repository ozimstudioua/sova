import { defineConfig } from 'vite';
import { svelte } from '@sveltejs/vite-plugin-svelte';

export default defineConfig({
  plugins: [svelte()],
  build: {
    outDir: '../internal/web/dist',
    // keep internal/web/dist/.gitkeep; package.json clears old assets instead
    emptyOutDir: false,
    chunkSizeWarningLimit: 800,
    // Never inline assets as data: URLs: the panel's CSP forbids them for fonts.
    assetsInlineLimit: 0,
    // The panel, and the billing site served on a domain of its own.
    rollupOptions: { input: { main: 'index.html', billing: 'billing.html' } },
  },
  server: {
    proxy: { '/api': process.env.SOVA_API || 'http://127.0.0.1:28471' },
  },
});
