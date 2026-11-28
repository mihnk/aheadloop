/**
 * A real coding agent using remote execution, observed in the
 * live console. Runs only with AL_AGENT=claude (scripts/demo-remote-agent.sh):
 * a central server and two workers run the checks; the developer client
 * (this console's upstream and the agent's hooks) has no Docker in its
 * path. It costs model usage per run.
 */
import { spawn } from 'node:child_process';
import { writeFileSync } from 'node:fs';
import { join } from 'node:path';
import { expect, test, type Page } from '@playwright/test';

const agent = process.env.AL_AGENT;
test.skip(agent !== 'claude', 'set AL_AGENT=claude (scripts/demo-remote-agent.sh) to run a real agent');

const env = (k: string) => process.env[k] ?? '';
const SHOTS = env('AL_SHOTS');

async function nav(page: Page, path: string) {
  await page.evaluate((p) => {
    window.history.pushState({}, '', p);
    window.dispatchEvent(new PopStateEvent('popstate'));
  }, path);
}

async function theme(page: Page, t: 'dark' | 'light') {
  await page.evaluate((x) => {
    localStorage.setItem('aheadloop.theme', x);
    document.documentElement.classList.toggle('dark', x === 'dark');
  }, t);
}

async function shot(page: Page, name: string, fullPage = false) {
  await page.waitForTimeout(700);
  await page.screenshot({ path: join(SHOTS, `${name}.png`), fullPage, mask: [page.getByText(/\/Users\/[^/\s]+|\/home\/[^/\s]+/)] });
}

test('a real Claude Code session verified by remote workers', async ({ page }) => {
  test.setTimeout(25 * 60_000);
  const ws = env('AL_WS');
  await page.goto(env('AL_LINK'));
  // Signed in (the one-time code in the fragment was exchanged) before navigating.
  await page.getByRole('link', { name: 'Workers' }).click();
  await expect(page.getByText('Registered workers')).toBeVisible();
  await expect(page.getByRole('cell', { name: /^w1/ })).toBeVisible();
  await expect(page.getByRole('cell', { name: /^w2/ })).toBeVisible();
  await shot(page, '01-workers-idle-dark');

  const prompt =
    'In pricing/pricing.go, add a one-line doc comment above the Item struct fields block saying amounts are in minor units. ' +
    'Keep the change minimal. If Aheadloop reports a failing verification, fix the cause in the code (not the tests).';
  const claude = spawn('claude', ['-p', prompt, '--permission-mode', 'acceptEdits', '--output-format', 'json'], { cwd: ws, env: process.env, stdio: ['ignore', 'pipe', 'pipe'] });
  let stdout = '';
  let stderr = '';
  claude.stdout.on('data', (b: Buffer) => (stdout += b.toString()));
  claude.stderr.on('data', (b: Buffer) => (stderr += b.toString()));
  const done = new Promise<number>((resolve) => claude.on('close', (code) => resolve(code ?? -1)));

  await nav(page, '/sessions');
  await expect(page.getByRole('cell', { name: /Claude Code/ }).first()).toBeVisible({ timeout: 240_000 });
  await page.getByRole('row').filter({ hasText: 'Claude Code' }).first().getByRole('link').first().click();
  await expect(page.getByText('required failed').first()).toBeVisible({ timeout: 900_000 });
  await shot(page, '02-agent-session-failing-dark');
  await nav(page, '/workers');
  await expect(page.getByText('Assignment history')).toBeVisible();
  await shot(page, '03-workers-assignments-dark', true);

  const code = await done;
  writeFileSync(join(env('AL_TMP'), 'claude.json'), stdout);
  writeFileSync(join(env('AL_TMP'), 'claude.err'), stderr);
  expect(code).toBe(0);
  await nav(page, '/sessions');
  await page.getByRole('row').filter({ hasText: 'Claude Code' }).first().getByRole('link').first().click();
  await expect(page.getByText('completion verified (gate passed)')).toBeVisible({ timeout: 300_000 });
  await shot(page, '04-agent-session-verified-dark', true);
  // The passing request's checks, with the worker each ran on.
  await page.getByRole('link', { name: /^req_/ }).first().click();
  await expect(page.getByText(/ran on worker/).first()).toBeVisible();
  await shot(page, '05-verifications-workers-dark');
  await theme(page, 'light');
  await shot(page, '05-verifications-workers-light');
  await nav(page, '/workers');
  await expect(page.getByText('Assignment history')).toBeVisible();
  await shot(page, '06-workers-light', true);
  await theme(page, 'dark');
  await nav(page, '/execution');
  await expect(page.getByText('Recent scheduling decisions').or(page.getByText('Scheduling decisions')).first()).toBeVisible();
  await shot(page, '07-execution-remote-dark');
});
