/**
 * Console screenshots of a central server (scripts/ui-remote-shots.sh):
 * workers, assignment history with a lost and reassigned generation, a
 * request's checks with the workers they ran on, the execution page. No
 * agent and no model usage.
 */
import { join } from 'node:path';
import { expect, test, type Page } from '@playwright/test';

test.skip(!process.env.AL_REMOTE_SHOTS, 'run through scripts/ui-remote-shots.sh');
const env = (k: string) => process.env[k] ?? '';

async function theme(page: Page, t: 'dark' | 'light') {
  await page.evaluate((x) => {
    localStorage.setItem('aheadloop.theme', x);
    document.documentElement.classList.toggle('dark', x === 'dark');
  }, t);
}
async function shot(page: Page, name: string, fullPage = false) {
  await page.waitForTimeout(700);
  await page.screenshot({ path: join(env('AL_SHOTS'), `${name}.png`), fullPage, mask: [page.getByText(/\/Users\/[^/\s]+|\/home\/[^/\s]+/)] });
}

test('central server in the live console', async ({ page }) => {
  await page.goto(env('AL_LINK'));
  await page.getByRole('link', { name: 'Workers' }).click();
  await expect(page.getByText('Assignment history')).toBeVisible();
  await expect(page.getByText(/lost/).first()).toBeVisible();
  await shot(page, '10-workers-dark', true);
  await theme(page, 'light');
  await shot(page, '10-workers-light', true);
  await theme(page, 'dark');
  await page.getByRole('link', { name: 'Verifications' }).click();
  await page.getByRole('button', { name: /^req_/ }).first().click();
  await expect(page.getByText(/ran on worker/).first()).toBeVisible();
  await shot(page, '11-verification-workers-dark');
  await theme(page, 'light');
  await shot(page, '11-verification-workers-light');
  await theme(page, 'dark');
  await page.keyboard.press('Escape'); // close the request detail
  await page.getByRole('link', { name: 'Execution' }).click();
  await expect(page.getByText('Recorded scheduling decisions')).toBeVisible();
  await shot(page, '12-execution-remote-dark', true);
});
