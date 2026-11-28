/// <reference lib="dom" />
/**
 * Three scripted sessions (agent-a/b/c, CLI-driven, not LLM
 * agents) submit overlapping verification at the same time against a real
 * daemon and real Docker; the live UI shows shared, reused and executed
 * results. Driven by scripts/demo-multiagent.sh (AL_BIN, AL_HOME, AL_WS,
 * AL_LINK, AL_SHOTS).
 */
import { execFile, execFileSync } from 'node:child_process';
import { join } from 'node:path';
import { promisify } from 'node:util';
import { expect, test, type Page } from '@playwright/test';

const run = promisify(execFile);
test.skip(!process.env.AL_WS, 'run through scripts/demo-multiagent.sh');
const env = (k: string): string => process.env[k] ?? '';
const BIN = env('AL_BIN');
const HOME = env('AL_HOME');
const WS = env('AL_WS');
const SHOTS = env('AL_SHOTS');
const ws = (a: string) => join(WS, `ws-${a}`);

interface Check {
  check: string;
  status: string;
  attempt_id?: string;
  disposition?: string;
}
interface Req {
  id: string;
  checks: Check[];
}

function al(dir: string, ...args: string[]): string {
  return execFileSync(BIN, ['--home', HOME, ...args], { cwd: dir, encoding: 'utf8', env: { ...process.env, AHEADLOOP_SESSION: '' }, timeout: 600_000 });
}

// Client-side navigation: the session token lives in page memory only.
async function nav(page: Page, path: string) {
  await page.evaluate((p) => {
    window.history.pushState({}, '', p);
    window.dispatchEvent(new PopStateEvent('popstate'));
  }, path);
}

async function shot(page: Page, name: string) {
  await page.waitForTimeout(500);
  // Local home paths (user names) are masked in retained screenshots.
  await page.screenshot({ path: join(SHOTS, `${name}.png`), fullPage: false, mask: [page.getByText(/\/Users\/[^/\s]+|\/home\/[^/\s]+/)] });
}

test('multi-agent coordination: shared, reused and independent executions', async ({ page }) => {
  test.slow();
  await page.goto(env('AL_LINK'));
  await expect(page.getByRole('heading', { name: 'Overview' })).toBeVisible();
  await nav(page, '/execution');
  await expect(page.getByText('Work not executed')).toBeVisible();

  // Overlapping submissions from three sessions at the same time.
  const submitted = await Promise.all(['a', 'b', 'c'].map((a) => run(BIN, ['--home', HOME, '--json', 'verify', '--async'], { cwd: ws(a), env: { ...process.env, AHEADLOOP_SESSION: '' } })));
  const ids = submitted.map((s) => (JSON.parse(s.stdout) as Req).id);
  await expect(page.getByText('Running executions')).toBeVisible();
  await shot(page, '16-multiagent-execution-dark');
  const done: Req[] = [];
  for (const [i, a] of ['a', 'b', 'c'].entries()) {
    al(ws(a), 'wait', '--request', ids[i] ?? '', '--all');
    done.push(JSON.parse(al(ws(a), '--json', 'status', '--request', ids[i] ?? '')) as Req);
  }
  const by = (name: string) => done.map((r) => r.checks.find((c) => c.check === name) as Check);
  // build/test: one execution, the other sessions joined it or reused it.
  for (const name of ['build', 'test']) {
    const cs = by(name);
    expect(cs.every((c) => c.status === 'passed')).toBe(true);
    expect(cs.filter((c) => c.disposition === 'executed')).toHaveLength(1);
    expect(cs.filter((c) => c.disposition === 'shared' || c.disposition === 'reused')).toHaveLength(2);
  }
  // integration (reuse "none"): executed independently for every request.
  const it = by('integration');
  expect(it.every((c) => c.disposition === 'executed' && c.status === 'passed')).toBe(true);
  expect(new Set(it.map((c) => c.attempt_id)).size).toBe(3);

  // A fourth round from one session, unchanged content: reused, not executed.
  const again = JSON.parse(al(ws('a'), '--json', 'verify')) as { request: Req };
  expect(again.request.checks.find((c) => c.check === 'test')?.disposition).toBe('reused');

  await expect(page.getByText(/reuse rate/)).toBeVisible();
  await shot(page, '17-multiagent-not-executed-dark');
  await nav(page, '/verifications');
  await expect(page.getByRole('cell', { name: /shared|reused/ }).first()).toBeVisible();
  await shot(page, '18-multiagent-verifications-dark');
  await nav(page, '/sessions');
  await expect(page.getByRole('row')).toHaveCount(4); // header + 3 sessions
  await shot(page, '19-multiagent-sessions-dark');
  await nav(page, '/analytics');
  await expect(page.getByText('Result reuse and incremental verification')).toBeVisible();
  await expect(page.getByText('Cache storage')).toBeVisible();
  await page.getByText('Result reuse and incremental verification').scrollIntoViewIfNeeded();
  await shot(page, '20-analytics-cache-dark');
  await page.evaluate(() => {
    localStorage.setItem('aheadloop.theme', 'light');
    document.documentElement.classList.toggle('dark', false);
  });
  await shot(page, '20-analytics-cache-light');
});
