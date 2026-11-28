/**
 * CI sessions in the live console (scripts/ui-ci-shots.sh): a coding-agent
 * session and a CI session of the same commit. The session list tells the
 * kinds apart; the CI session shows the run context as reported and the
 * commit binding as verified; checks show reused versus fresh executions.
 * Runs only with AL_CI_LINK set.
 */
import { join } from 'node:path';
import { expect, test, type Page } from '@playwright/test';

const link = process.env.AL_CI_LINK ?? '';
const SHOTS = process.env.AL_SHOTS ?? '';
const CI_SESSION = process.env.AL_CI_SESSION ?? '';
test.skip(link === '', 'set AL_CI_LINK (scripts/ui-ci-shots.sh)');

async function theme(page: Page, t: 'dark' | 'light') {
  await page.evaluate((x) => {
    localStorage.setItem('aheadloop.theme', x);
    document.documentElement.classList.toggle('dark', x === 'dark');
  }, t);
}

async function nav(page: Page, path: string) {
  await page.evaluate((p) => {
    window.history.pushState({}, '', p);
    window.dispatchEvent(new PopStateEvent('popstate'));
  }, path);
}

async function shot(page: Page, name: string) {
  if (!SHOTS) return;
  await page.waitForTimeout(600);
  await page.screenshot({ path: join(SHOTS, `${name}.png`), mask: [page.getByText(/\/Users\/[^/\s]+|\/home\/[^/\s]+|\/tmp\/al-[^\s]+/)] });
}

test('developer, agent and CI sessions; reused versus fresh', async ({ page }) => {
  test.setTimeout(5 * 60_000);
  await page.goto(link);
  await page.getByRole('link', { name: 'Agent Sessions' }).click();
  await expect(page.getByRole('cell', { name: /coding agent/ }).first()).toBeVisible();
  await expect(page.getByRole('cell', { name: /GitHub Actions/ }).first()).toBeVisible();
  await expect(page.getByText(/example\/ci-console/).first()).toBeVisible();
  for (const t of ['dark', 'light'] as const) {
    await theme(page, t);
    await shot(page, `01-sessions-kinds-${t}`);
  }
  await theme(page, 'dark');
  await nav(page, `/sessions/${CI_SESSION}`);
  await expect(page.getByText('CI run').first()).toBeVisible();
  await expect(page.getByText(/not verified against the forge/).first()).toBeVisible();
  await expect(page.getByText(/verified/).first()).toBeVisible();
  await expect(page.getByText(/CI gate/).first()).toBeVisible();
  for (const t of ['dark', 'light'] as const) {
    await theme(page, t);
    await shot(page, `02-ci-session-${t}`);
  }
  await theme(page, 'dark');
  await page.getByRole('link', { name: 'Verifications', exact: true }).click();
  await page.getByRole('row').filter({ hasText: 'CI gate' }).first().getByRole('button').first().click();
  await expect(page.getByText(/reused from execution/).first()).toBeVisible();
  await expect(page.getByText(/fresh execution required/).first()).toBeVisible();
  await expect(page.getByText(/CI merge policy/).first()).toBeVisible();
  for (const t of ['dark', 'light'] as const) {
    await theme(page, t);
    await shot(page, `03-ci-request-${t}`);
  }
});
