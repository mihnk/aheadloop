import { realpathSync, existsSync } from 'node:fs';
import { dirname, relative, resolve, sep } from 'node:path';
import { fileURLToPath } from 'node:url';
import { defineConfig } from '@playwright/test';

// Screenshots never land in the repository's committed docs/ assets
// (scripts/assets-guard.sh applies the same rule).
const shots = process.env.AL_SHOTS;
if (shots) {
  const real = (p: string): string => (existsSync(p) ? realpathSync(p) : resolve(real(dirname(p)), p.split(sep).pop() ?? ''));
  const root = realpathSync(resolve(dirname(fileURLToPath(import.meta.url)), '..'));
  const rel = relative(resolve(root, 'docs'), real(resolve(shots)));
  if (!rel.startsWith('..') && process.env.AL_ALLOW_DOCS_WRITE !== '1') {
    throw new Error(`refusing to write screenshots into docs/${rel}: committed documentation assets are never overwritten (override: AL_ALLOW_DOCS_WRITE=1)`);
  }
}

// Real-API browser tests of the live UI. They need a running daemon, real
// Docker and `aheadloop ui`; scripts/ui-e2e.sh sets that up. The system
// Chrome is used (no browser download).
export default defineConfig({
  testDir: './e2e',
  timeout: 15 * 60_000,
  expect: { timeout: 120_000 },
  fullyParallel: false,
  workers: 1,
  reporter: [['list']],
  use: { baseURL: process.env.AL_LINK ? new URL(process.env.AL_LINK).origin : undefined, channel: 'chrome', headless: true, actionTimeout: 60_000, viewport: { width: 1440, height: 900 }, colorScheme: 'dark' },
});
