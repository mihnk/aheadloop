/**
 * Organization console (scripts/demo-org-console.sh): organizational visibility in
 * the live console of a central server, as an organization administrator
 * (AL_ORG_VIEW=admin) and as an ordinary team member (AL_ORG_VIEW=member).
 * The member must not see other teams, their projects, their quotas or the
 * audit history. No agent, no model usage.
 */
import { join } from 'node:path';
import { expect, test, type Page } from '@playwright/test';

test.skip(!process.env.AL_ORG_VIEW, 'run through scripts/demo-org-console.sh');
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

test('organizational visibility in the console', async ({ page }) => {
  const view = env('AL_ORG_VIEW');
  await page.goto(env('AL_LINK'));
  await page.getByRole('link', { name: 'Organization' }).click();
  await expect(page.getByRole('heading', { name: 'Teams' })).toBeVisible();
  if (view === 'admin') {
    for (const t of ['backend', 'frontend', 'data']) await expect(page.getByRole('cell', { name: t, exact: true }).first()).toBeVisible();
    await expect(page.getByText('administrator view')).toBeVisible();
    await shot(page, 'admin-organization-dark');
    await theme(page, 'light');
    await shot(page, 'admin-organization-light');
    await theme(page, 'dark');
    await page.getByRole('link', { name: 'Audit' }).click();
    await expect(page.getByText(/hash chain verified/)).toBeVisible();
    await expect(page.getByText('denied').first()).toBeVisible();
    await shot(page, 'admin-audit-dark');
    await theme(page, 'light');
    await shot(page, 'admin-audit-light');
    await theme(page, 'dark');
    await page.getByRole('link', { name: 'Analytics' }).click();
    await page.getByRole('button', { name: 'team backend' }).click();
    await expect(page.getByText(/scope: team backend/)).toBeVisible();
    await shot(page, 'admin-analytics-team-dark');
    await page.getByRole('link', { name: 'Workers' }).click();
    await expect(page.getByText('Registered workers')).toBeVisible();
    await shot(page, 'admin-workers-dark');
    return;
  }
  // An ordinary member (bob, frontend): only frontend is visible.
  await expect(page.getByText('your teams only')).toBeVisible();
  await expect(page.getByRole('cell', { name: 'frontend', exact: true }).first()).toBeVisible();
  for (const hidden of ['backend', 'data', 'payments', 'ledger', 'data-pipeline']) {
    await expect(page.getByRole('cell', { name: hidden, exact: true })).toHaveCount(0);
  }
  await expect(page.getByText('team/backend')).toHaveCount(0);
  await shot(page, 'member-organization-dark');
  await theme(page, 'light');
  await shot(page, 'member-organization-light');
  await theme(page, 'dark');
  await page.getByRole('link', { name: 'Audit' }).click();
  await expect(page.getByText(/organization or team administrator/)).toBeVisible();
  await shot(page, 'member-audit-forbidden-dark');
  await page.getByRole('link', { name: 'Analytics' }).click();
  await expect(page.getByRole('button', { name: 'team backend' })).toHaveCount(0);
  await shot(page, 'member-analytics-dark');
});
