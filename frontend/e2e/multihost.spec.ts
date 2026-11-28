/**
 * Multi-host recovery screenshots (scripts/demo-multihost-recovery.sh): the console
 * of an administrator watching workers in two VMs, at the phase named by
 * AL_PHASE. No agent, no model usage.
 */
import { join } from 'node:path';
import { expect, test, type Page } from '@playwright/test';

test.skip(!process.env.AL_PHASE, 'run through scripts/demo-multihost-recovery.sh');
const env = (k: string) => process.env[k] ?? '';

async function theme(page: Page, t: 'dark' | 'light') {
  await page.evaluate((x) => {
    localStorage.setItem('aheadloop.theme', x);
    document.documentElement.classList.toggle('dark', x === 'dark');
  }, t);
}
async function shot(page: Page, name: string, fullPage = true) {
  await page.waitForTimeout(800);
  await page.screenshot({ path: join(env('AL_SHOTS'), `${name}.png`), fullPage, mask: [page.getByText(/\/Users\/[^/\s]+|\/home\/[^/\s]+/)] });
}

test('multi-host lifecycle in the console', async ({ page }) => {
  const phase = env('AL_PHASE');
  await page.goto(env('AL_LINK'));
  await page.getByRole('link', { name: 'Workers' }).click();
  await expect(page.getByText('Registered workers')).toBeVisible();
  if (phase === 'waiting') {
    // A lost generation waits for an eligible worker: the check names no
    // worker and says why it waits (both themes).
    await page.getByRole('link', { name: 'Verifications' }).click();
    await page.getByRole('button', { name: /^req_/ }).first().click();
    await expect(page.getByText(/waiting for reassignment/).first()).toBeVisible();
    await shot(page, `${phase}-verification-dark`, false);
    await theme(page, 'light');
    await shot(page, `${phase}-verification-light`, false);
    return;
  }
  if (phase === 'draining') {
    await expect(page.getByText(/draining|drained/).first()).toBeVisible();
    await shot(page, `${phase}-workers-dark`);
    return;
  }
  await shot(page, `${phase}-workers-dark`);
  await theme(page, 'light');
  await shot(page, `${phase}-workers-light`);
  await theme(page, 'dark');
  await page.getByRole('link', { name: 'Execution' }).click();
  await expect(page.getByText('Recorded scheduling decisions')).toBeVisible();
  await shot(page, `${phase}-execution-dark`);
  await page.getByRole('link', { name: 'Analytics' }).click();
  await expect(page.getByText('Remote content transfer')).toBeVisible();
  await shot(page, `${phase}-analytics-dark`);
  await page.getByRole('link', { name: 'Verifications' }).click();
  await page.getByRole('button', { name: /^req_/ }).first().click();
  await expect(page.getByText(/ran on worker/).first()).toBeVisible();
  await shot(page, `${phase}-verification-dark`, false);
});
