/// <reference lib="dom" />
/**
 * Live UI end-to-end test against a real daemon, real Docker and the real
 * browser API (no mocks). Driven by scripts/ui-e2e.sh, which provides:
 * AL_BIN, AL_HOME, AL_WS_A, AL_WS_B, AL_LINK, AL_SHOTS.
 */
import { execFileSync } from 'node:child_process';
import { readFileSync, writeFileSync } from 'node:fs';
import { join } from 'node:path';
import { expect, test, type Page } from '@playwright/test';

const env = (k: string): string => {
  const v = process.env[k];
  if (!v) throw new Error(`${k} is not set (run scripts/ui-e2e.sh)`);
  return v;
};
const BIN = env('AL_BIN');
const HOME = env('AL_HOME');
const WS_A = env('AL_WS_A');
const WS_B = env('AL_WS_B');
const SHOTS = env('AL_SHOTS');

function al(ws: string, ...args: string[]): string {
  try {
    return execFileSync(BIN, ['--home', HOME, ...args], { cwd: ws, encoding: 'utf8', env: { ...process.env, AHEADLOOP_SESSION: '' }, timeout: 600_000 });
  } catch (e) {
    const err = e as { status?: number; stdout?: string };
    if (args[0] === 'verify' && err.status === 1) return err.stdout ?? ''; // a failed check is an expected outcome here
    throw e;
  }
}

/** A fresh one-time sign-in link from the running UI process. */
function freshLink(): string {
  const m = /http:\/\/\S+#login=[A-Za-z0-9_-]+/.exec(al(WS_A, 'ui', '--no-open'));
  if (!m) throw new Error('no sign-in link');
  return m[0];
}

async function shot(page: Page, name: string) {
  await page.waitForTimeout(400);
  // Local home paths (user names) are masked in retained screenshots.
  await page.screenshot({ path: join(SHOTS, `${name}.png`), fullPage: false, mask: [page.getByText(/\/Users\/[^/\s]+|\/home\/[^/\s]+/)] });
}

// The session token lives in page memory only: a reload or a full
// navigation signs the page out. Themes and routes change in place.
async function setTheme(page: Page, theme: 'dark' | 'light') {
  await page.evaluate((t) => {
    localStorage.setItem('aheadloop.theme', t);
    document.documentElement.classList.toggle('dark', t === 'dark');
  }, theme);
}

async function nav(page: Page, path: string) {
  await page.evaluate((p) => {
    window.history.pushState({}, '', p);
    window.dispatchEvent(new PopStateEvent('popstate'));
  }, path);
}

const pricing = (ws: string) => join(ws, 'pricing', 'pricing.go');

test('live product workflow through the browser', async ({ page, browser }) => {
  test.slow();
  // 1. Sign in with the one-time link; the fragment is removed afterwards.
  await page.goto(env('AL_LINK'));
  await expect(page.getByRole('heading', { name: 'Overview' })).toBeVisible();
  expect(page.url()).not.toContain('login=');
  await expect(page.getByRole('status').filter({ hasText: 'live' }).first()).toBeVisible();
  await expect(page.getByText('No sessions yet')).toBeVisible();
  await shot(page, '01-overview-empty-dark');

  // No cookie and nothing stored: the token lives in page memory only (cookies
  // are not isolated by port, so a cookie would reach other local services).
  expect(await page.context().cookies()).toHaveLength(0);
  expect(await page.evaluate(() => document.cookie)).toBe('');
  expect(await page.evaluate(() => JSON.stringify({ ...localStorage, ...sessionStorage }))).not.toMatch(/token|Bearer/i);

  // A used link does not work again, in another browser or after a reload.
  const other = await browser.newContext({ colorScheme: 'dark' });
  const p2 = await other.newPage();
  await p2.goto(env('AL_LINK'));
  await expect(p2.getByText('This sign-in link is no longer valid')).toBeVisible();
  await other.close();
  await page.reload();
  await expect(page.getByText('Sign in from your terminal')).toBeVisible();
  await page.goto(freshLink());
  await expect(page.getByRole('heading', { name: 'Overview' })).toBeVisible();
  expect(page.url()).not.toContain('login=');

  // The browser API is read-only, even from the signed-in page.
  const post = await page.evaluate(async () => (await fetch('/api/v1/sessions', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: '{}' })).status);
  expect(post).toBe(405);

  // 2. A session appears live, without reloading.
  await page.getByRole('link', { name: 'Agent Sessions' }).click();
  await expect(page.getByText('No sessions match')).toBeVisible();
  al(WS_A, 'session', 'start', '--agent', 'e2e-a', '--developer', 'e2e', '--team', 'ui');
  al(WS_A, 'verify');
  await expect(page.getByRole('cell', { name: 'required passed' }).first()).toBeVisible();
  // A session started with a named agent and no provider is a coding-agent session (engine SessionKind).
  await expect(page.getByRole('cell', { name: /coding agent/ }).first()).toBeVisible();

  // 3. A deterministic failure: the failed check and gate show up live.
  writeFileSync(pricing(WS_A), readFileSync(pricing(WS_A), 'utf8').replace('(amount*bps + 5000) / 10000', 'amount * bps / 10000'));
  const sessionA = /sess_[0-9a-f]+/.exec(al(WS_A, 'session', 'list'))?.[0] ?? '';
  await nav(page, `/sessions/${sessionA}`);
  al(WS_A, 'verify', '--async');
  await expect(page.getByText('required failed').first()).toBeVisible();
  await expect(page.getByText('Gate for the workspace as it is now')).toBeVisible();
  await expect(page.getByRole('cell', { name: 'failed', exact: true }).first()).toBeVisible();
  await shot(page, '02-session-failed-dark');
  await setTheme(page, 'light');
  await expect(page.getByText('required failed').first()).toBeVisible();
  await shot(page, '02-session-failed-light');
  await setTheme(page, 'dark');

  // 4. The failing request, its check output (text only, redacted) and its gate.
  await page.getByRole('link', { name: 'Verifications' }).click();
  await page.getByRole('row').filter({ hasText: 'required failed' }).first().getByRole('button').click();
  await expect(page.getByText('Gate for this request')).toBeVisible();
  const testRow = page.locator('div.border-t').filter({ hasText: /^test/ }).first();
  await testRow.getByRole('button', { name: 'Show log' }).click();
  await expect(page.getByText(/FAIL|--- FAIL/).first()).toBeVisible();
  await shot(page, '03-request-drawer-dark');
  await page.keyboard.press('Escape');

  // 5. The correction: a new verification and an updated gate.
  writeFileSync(pricing(WS_A), readFileSync(pricing(WS_A), 'utf8').replace('amount * bps / 10000', '(amount*bps + 5000) / 10000'));
  await nav(page, `/sessions/${sessionA}`);
  al(WS_A, 'verify');
  await expect(page.getByRole('cell', { name: /required passed/ }).first()).toBeVisible();
  await expect(page.getByText(/observed \(stat-validated\)/)).toBeVisible();
  await expect(page.getByText(/gate passed|^passed$/).first()).toBeVisible();
  await shot(page, '04-session-fixed-dark');

  // 6. Concurrent sessions: two workspaces verified at the same time.
  al(WS_B, 'session', 'start', '--agent', 'e2e-b', '--developer', 'e2e-2', '--team', 'ui');
  await page.getByRole('link', { name: 'Execution' }).click();
  writeFileSync(join(WS_A, 'pricing', 'extra.go'), 'package pricing\n\n// Extra exists to change the snapshot.\nconst Extra = 1\n');
  writeFileSync(join(WS_B, 'pricing', 'extra.go'), 'package pricing\n\n// Extra exists to change the snapshot.\nconst Extra = 2\n');
  al(WS_A, 'verify', '--async');
  al(WS_B, 'verify', '--async');
  await expect(page.getByText('Recorded scheduling decisions')).toBeVisible();
  await shot(page, '05-execution-concurrent-dark');
  al(WS_A, 'wait');
  al(WS_B, 'wait');
  await page.getByRole('link', { name: 'Agent Sessions' }).click();
  await expect(page.getByRole('row')).toHaveCount(3); // header + 2 sessions

  // 7. The daemon stops: the console says so and marks data stale.
  al(WS_A, 'daemon', 'stop');
  await expect(page.getByRole('alert').filter({ hasText: 'Daemon not running' })).toBeVisible();
  await shot(page, '06-daemon-stopped-dark');

  // 8. The daemon restarts: reconnects by itself, history is still there.
  al(WS_A, 'daemon', 'start');
  await expect(page.getByRole('alert').filter({ hasText: 'Daemon not running' })).toHaveCount(0);
  await expect(page.getByRole('row')).toHaveCount(3);

  // 8a. Persistent result reuse: unchanged content after the restart.
  // fmt opts into result reuse: it is satisfied by the earlier execution and
  // shown as reused with its origin, never as a new execution; build, vet and
  // test (mutable Go build cache) execute again.
  al(WS_A, 'verify');
  await page.getByRole('link', { name: 'Verifications', exact: true }).click();
  await page.getByRole('row').filter({ hasText: 'reused' }).first().getByRole('button').first().click();
  await expect(page.getByText('Not executed for this request.').first()).toBeVisible();
  await expect(page.getByText(/cache hit: reused execution/).first()).toBeVisible();
  await expect(page.getByText(/reused from execution/).first()).toBeVisible();
  await shot(page, '13-request-reused-dark');
  await setTheme(page, 'light');
  await shot(page, '13-request-reused-light');
  await setTheme(page, 'dark');
  await page.keyboard.press('Escape');
  await nav(page, `/sessions/${sessionA}`);
  await expect(page.getByText('reused result').first()).toBeVisible();
  await shot(page, '14-session-reused-gate-dark');
  await page.getByRole('link', { name: 'Execution' }).click();
  await expect(page.getByText('Work not executed')).toBeVisible();
  await shot(page, '15-execution-not-executed-dark');

  // 9. The remaining screens, both themes.
  for (const [nav, name, heading] of [
    ['Overview', '07-overview', 'Overview'],
    ['Analytics', '08-analytics', 'Analytics'],
    ['Policies', '09-policies', 'Policies'],
    ['Integrations', '10-integrations', 'Integrations'],
    ['Settings', '11-setup', 'Settings'],
  ] as const) {
    await page.getByRole('link', { name: nav, exact: true }).click();
    await expect(page.getByRole('heading', { name: heading, exact: true })).toBeVisible();
    await expect(page.getByRole('status', { name: 'Loading' })).toHaveCount(0);
    await shot(page, `${name}-dark`);
    await setTheme(page, 'light');
    await expect(page.getByRole('heading', { name: heading, exact: true })).toBeVisible();
    await shot(page, `${name}-light`);
    await setTheme(page, 'dark');
  }
  await page.getByRole('link', { name: 'Policies', exact: true }).click();
  await page.getByRole('link', { name: 'go-service' }).click();
  await expect(page.getByText('Approved checks')).toBeVisible();
  await shot(page, '12-policy-detail-dark');

  // A new link still works for a new browser (the running UI mints it).
  const ctx3 = await browser.newContext({ colorScheme: 'light' });
  const p3 = await ctx3.newPage();
  await p3.goto(freshLink());
  await expect(p3.getByRole('heading', { name: 'Overview' })).toBeVisible();
  await ctx3.close();
});
