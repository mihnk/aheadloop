import { fileURLToPath, URL } from 'node:url';
import react from '@vitejs/plugin-react';
import tailwindcss from '@tailwindcss/vite';
import { defineConfig } from 'vitest/config';
import { thirdPartyNotices } from './third-party-notices.ts';

export default defineConfig({
  plugins: [react(), tailwindcss(), thirdPartyNotices()],
  resolve: {
    alias: { '@': fileURLToPath(new URL('./src', import.meta.url)) },
  },
  // Development against a running `aheadloop ui --dev-origin http://localhost:5173`:
  // the dev server forwards the browser API to it (same origin for the browser).
  server: {
    port: 5173,
    strictPort: true,
    proxy: { '/api': { target: process.env.AHEADLOOP_UI ?? 'http://127.0.0.1:7420', changeOrigin: false } },
  },
  test: {
    include: ['src/**/*.test.ts'],
    environment: 'node',
  },
});
