/**
 * A real coding agent observed through the live UI.
 * Runs only with AL_AGENT=claude (scripts/ui-agent-demo.sh): it starts a
 * real `claude -p` session in a workspace with the Aheadloop hooks
 * installed, and watches the session appear, fail, get fixed and complete
 * in the browser. It costs a few cents of model usage per run.
 */
import { spawn } from 'node:child_process';
import { writeFileSync } from 'node:fs';
import { join } from 'node:path';
import { expect, test } from '@playwright/test';

const agent = process.env.AL_AGENT;
test.skip(agent !== 'claude', 'set AL_AGENT=claude (scripts/ui-agent-demo.sh) to run a real agent');

test('a real Claude Code session in the live UI', async ({ page }) => {
  test.setTimeout(20 * 60_000);
  const ws = process.env.AL_WS_A ?? '';
  const shots = process.env.AL_SHOTS ?? '';
  const out = join(process.env.AL_TMP ?? ws, 'claude.json');
  await page.goto(process.env.AL_LINK ?? '');
  await page.getByRole('link', { name: 'Agent Sessions' }).click();
  await expect(page.getByText('No sessions match')).toBeVisible();

  const prompt =
    'In pricing/pricing.go, add a one-line doc comment above the Item struct fields block saying amounts are in minor units. ' +
    'Keep the change minimal. If Aheadloop reports a failing verification, fix the cause in the code (not the tests).';
  const claude = spawn('claude', ['-p', prompt, '--permission-mode', 'acceptEdits', '--output-format', 'json'], { cwd: ws, env: process.env, stdio: ['ignore', 'pipe', 'pipe'] });
  let stdout = '';
  claude.stdout.on('data', (b: Buffer) => (stdout += b.toString()));
  const done = new Promise<number>((resolve) => claude.on('close', (code) => resolve(code ?? -1)));

  // The session appears live, created by the SessionStart hook.
  await expect(page.getByRole('cell', { name: /Claude Code/ }).first()).toBeVisible({ timeout: 180_000 });
  await page.waitForTimeout(1500);
  await page.screenshot({ path: join(shots, '20-agent-session-live-dark.png') });
  await page.getByRole('row').filter({ hasText: 'Claude Code' }).first().getByRole('link').click();
  // The planted failure is reported for the agent's first change.
  await expect(page.getByText('required failed').first()).toBeVisible({ timeout: 600_000 });
  await page.screenshot({ path: join(shots, '21-agent-session-failing-dark.png') });

  const code = await done;
  writeFileSync(out, stdout);
  expect(code).toBe(0);
  // Completion boundary: the agent finished on a verified workspace.
  await expect(page.getByText('completion verified (gate passed)')).toBeVisible({ timeout: 120_000 });
  await page.screenshot({ path: join(shots, '22-agent-session-verified-dark.png'), fullPage: true });
  await page.getByRole('link', { name: 'Integrations' }).click();
  await expect(page.getByText(/observed: 1 sessions/).first()).toBeVisible();
  await page.screenshot({ path: join(shots, '23-integrations-observed-dark.png') });
});
