/// <reference lib="dom" />
/**
 * screenshots of a real artifact pipeline in the live UI (consumed
 * and published artifacts, reuse). Driven by scripts/demo-go-artifacts.sh
 * when AL_UI=1 (AL_BIN, AL_HOME, AL_WS, AL_LINK, AL_SHOTS).
 */
import { execFileSync } from 'node:child_process';
import { join } from 'node:path';
import { expect, test, type Page } from '@playwright/test';

test.skip(!process.env.AL_WS, 'run through scripts/demo-go-artifacts.sh with AL_UI=1');
const env = (k: string): string => process.env[k] ?? '';

async function nav(page: Page, path: string) {
  await page.evaluate((p) => {
    window.history.pushState({}, '', p);
    window.dispatchEvent(new PopStateEvent('popstate'));
  }, path);
}

async function shot(page: Page, name: string) {
  await page.waitForTimeout(500);
  await page.screenshot({ path: join(env('AL_SHOTS'), `${name}.png`), fullPage: false, mask: [page.getByText(/\/Users\/[^/\s]+|\/home\/[^/\s]+/)] });
}

test('artifact pipeline in the live UI', async ({ page }) => {
  const out = execFileSync(env('AL_BIN'), ['--home', env('AL_HOME'), '--json', 'status'], { cwd: env('AL_WS'), encoding: 'utf8' });
  const last = (JSON.parse(out) as { session: { last_request: string } }).session.last_request;
  await page.goto(env('AL_LINK'));
  await expect(page.getByRole('heading', { name: 'Overview' })).toBeVisible();
  await nav(page, `/verifications?request=${last}`);
  await expect(page.getByText(/consumes deps\.modules/).first()).toBeVisible();
  await expect(page.getByText(/published artifact svc: file/).first()).toBeVisible();
  await shot(page, '06-go-pipeline-request-dark');
  await page.keyboard.press('Escape');
  await nav(page, '/execution');
  await page.getByText('Recent artifacts').scrollIntoViewIfNeeded();
  await shot(page, '07-go-pipeline-artifacts-dark');
  await nav(page, '/analytics');
  await page.getByText('Cache storage').scrollIntoViewIfNeeded();
  await shot(page, '08-analytics-storage-dark');
});
