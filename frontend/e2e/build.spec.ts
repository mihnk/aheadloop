/// <reference lib="dom" />
/**
 * A real container image build through Aheadloop (Docker
 * BuildKit, driven by the daemon), a smoke test that runs in the built image,
 * changed input, failure and cancellation, observed in the live UI. Driven by
 * scripts/demo-image-build.sh (AL_BIN, AL_HOME, AL_WS, AL_LINK, AL_SHOTS, AL_OUT).
 */
import { execFileSync } from 'node:child_process';
import { readFileSync, writeFileSync } from 'node:fs';
import { join } from 'node:path';
import { expect, test, type Page } from '@playwright/test';

test.skip(!process.env.AL_WS, 'run through scripts/demo-image-build.sh');
const env = (k: string): string => process.env[k] ?? '';
const BIN = env('AL_BIN');
const HOME = env('AL_HOME');
const WS = env('AL_WS');
const SHOTS = env('AL_SHOTS');

interface Check {
  check: string;
  status: string;
  disposition?: string;
  duration_ms?: number;
  image_id?: string;
  outputs?: { name: string; kind: string; digest: string; artifact: string }[];
  cache?: { status: string };
}
interface Req {
  id: string;
  state: string;
  checks: Check[];
}

function al(...args: string[]): string {
  try {
    return execFileSync(BIN, ['--home', HOME, ...args], { cwd: WS, encoding: 'utf8', env: { ...process.env, AHEADLOOP_SESSION: '' }, timeout: 900_000 });
  } catch (e) {
    const err = e as { stdout?: string };
    return err.stdout ?? '';
  }
}

function verify(...flags: string[]): Req {
  const first = JSON.parse(al('--json', 'verify', '--async', ...flags)) as Req;
  for (let i = 0; i < 900; i++) {
    const r = JSON.parse(al('--json', 'status', '--request', first.id)) as Req;
    if (r.state !== 'active') return r;
    execFileSync('sleep', ['1']);
  }
  throw new Error('request did not finish');
}

const by = (r: Req, name: string) => r.checks.find((c) => c.check === name) as Check;

async function nav(page: Page, path: string) {
  await page.evaluate((p) => {
    window.history.pushState({}, '', p);
    window.dispatchEvent(new PopStateEvent('popstate'));
  }, path);
}

async function shot(page: Page, name: string) {
  await page.waitForTimeout(500);
  await page.screenshot({ path: join(SHOTS, `${name}.png`), fullPage: false, mask: [page.getByText(/\/Users\/[^/\s]+|\/home\/[^/\s]+/)] });
}

test('native image build: build, smoke, change, failure, cancellation', async ({ page }) => {
  test.slow();
  const out: Record<string, unknown> = {};
  await page.goto(env('AL_LINK'));
  await expect(page.getByRole('heading', { name: 'Overview' })).toBeVisible();

  // 1. Build and smoke test in the built image.
  const r1 = verify();
  expect(by(r1, 'image').status).toBe('passed');
  const img1 = by(r1, 'image').outputs?.[0];
  expect(img1?.kind).toBe('image');
  expect(by(r1, 'smoke').status).toBe('passed');
  expect(by(r1, 'smoke').image_id).toBe(img1?.digest);
  out.first_image = img1?.digest;
  out.first_artifact = img1?.artifact;
  out.first_build_ms = by(r1, 'image').duration_ms;

  await nav(page, `/verifications?request=${r1.id}`);
  await expect(page.getByText('image build').first()).toBeVisible();
  await expect(page.getByText(/published artifact image: image/).first()).toBeVisible();
  await shot(page, '01-image-build-request-dark');
  const imageRow = page.locator('div.border-t').filter({ hasText: /^image/ }).first();
  await imageRow.getByRole('button', { name: 'Show log' }).click();
  await expect(page.getByText(/naming to aheadloop\.local|exporting to image|writing image/).first()).toBeVisible();
  await shot(page, '02-image-build-log-dark');
  await page.keyboard.press('Escape');

  // 2. Unchanged input, fresh execution: BuildKit's own layer cache makes the
  // rebuild fast (that is BuildKit caching, not Aheadloop result reuse).
  const r2 = verify('--no-reuse');
  out.rebuild_unchanged_ms = by(r2, 'image').duration_ms;
  out.rebuild_unchanged_same_image = by(r2, 'image').outputs?.[0]?.digest === img1?.digest;
  expect(by(r2, 'image').status).toBe('passed');

  // 3a. A comment-only change: the build runs (builds are never reused) but
  // produces the identical image, so the smoke test is reused.
  const pricing = join(WS, 'pricing', 'pricing.go');
  writeFileSync(pricing, readFileSync(pricing, 'utf8') + '\n// Rounding: half up.\n');
  const r3a = verify();
  expect(by(r3a, 'image').disposition).toBe('executed');
  out.comment_change_same_image = by(r3a, 'image').outputs?.[0]?.digest === by(r2, 'image').outputs?.[0]?.digest;
  out.comment_change_smoke = by(r3a, 'smoke').disposition;
  // 3b. A behaviour change: a new image, the smoke test runs again in it.
  const main = join(WS, 'cmd', 'quote', 'main.go');
  writeFileSync(main, readFileSync(main, 'utf8').replace('fmt.Println("total", total)', 'fmt.Println("total:", total)'));
  const r3 = verify();
  const img3 = by(r3, 'image').outputs?.[0]?.digest;
  expect(img3).toBeTruthy();
  expect(img3).not.toBe(img1?.digest);
  expect(by(r3, 'smoke').disposition).toBe('executed');
  out.changed_image = img3;

  // 4. A failing build: the dependent smoke test is skipped, the gate fails.
  const df = join(WS, 'Dockerfile');
  const good = readFileSync(df, 'utf8');
  writeFileSync(df, good.replace('RUN go build', 'RUN false && go build'));
  const r4 = verify();
  expect(by(r4, 'image').status).toBe('failed');
  expect(by(r4, 'smoke').status).toBe('skipped');
  out.failed_build = by(r4, 'image').status;
  await nav(page, `/verifications?request=${r4.id}`);
  await expect(page.getByText(/image build failed/).first()).toBeVisible();
  await shot(page, '03-image-build-failed-dark');
  await page.keyboard.press('Escape');

  // 5. Cancellation of a running build.
  writeFileSync(df, good.replace('RUN go build', 'RUN sleep 120 && go build'));
  const started = JSON.parse(al('--json', 'verify', '--async')) as Req;
  await nav(page, '/execution');
  await expect(page.getByRole('cell', { name: 'image', exact: true }).first()).toBeVisible();
  await shot(page, '04-image-build-running-dark');
  execFileSync('sleep', ['4']);
  al('cancel', '--request', started.id);
  let r5: Req = started;
  for (let i = 0; i < 60; i++) {
    r5 = JSON.parse(al('--json', 'status', '--request', started.id)) as Req;
    if (r5.state !== 'active') break;
    execFileSync('sleep', ['1']);
  }
  expect(by(r5, 'image').status).toBe('cancelled');
  out.cancelled_build = by(r5, 'image').status;
  writeFileSync(df, good);

  // 6. Back to a good Dockerfile; the Execution page lists the artifacts.
  const r6 = verify();
  expect(by(r6, 'smoke').status).toBe('passed');
  await nav(page, '/execution');
  await expect(page.getByText('Recent artifacts')).toBeVisible();
  await page.getByText('Recent artifacts').scrollIntoViewIfNeeded();
  await shot(page, '05-execution-artifacts-dark');
  await page.evaluate(() => {
    localStorage.setItem('aheadloop.theme', 'light');
    document.documentElement.classList.toggle('dark', false);
  });
  await shot(page, '05-execution-artifacts-light');
  writeFileSync(env('AL_OUT'), JSON.stringify(out, null, 2));
});
