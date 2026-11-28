/**
 * the live console against a Kubernetes-hosted server
 * (scripts/demo-k8s-console.sh). The Workers page shows the executor's
 * actual Kubernetes data: backend, cluster, namespace, Job states, the
 * scheduling reason of an unschedulable Pod, requested resources and
 * measured latencies. Runs only with AL_K8S_LINK set.
 */
import { join } from 'node:path';
import { expect, test, type Page } from '@playwright/test';

const link = process.env.AL_K8S_LINK ?? '';
const SHOTS = process.env.AL_SHOTS ?? '';
test.skip(link === '', 'set AL_K8S_LINK (scripts/demo-k8s-console.sh)');

async function theme(page: Page, t: 'dark' | 'light') {
  await page.evaluate((x) => {
    localStorage.setItem('aheadloop.theme', x);
    document.documentElement.classList.toggle('dark', x === 'dark');
  }, t);
}

async function shot(page: Page, name: string) {
  if (!SHOTS) return;
  await page.waitForTimeout(800);
  await page.getByText(/Kubernetes · k8s-exec/).first().scrollIntoViewIfNeeded();
  await page.evaluate(() => window.scrollBy(0, -120));
  await page.screenshot({ path: join(SHOTS, `${name}.png`), mask: [page.getByText(/\/Users\/[^/\s]+|\/home\/[^/\s]+|\/tmp\/al-[^\s]+/)] });
}

test('Kubernetes execution data on the Workers page', async ({ page }) => {
  test.setTimeout(10 * 60_000);
  await page.setViewportSize({ width: 1440, height: 1500 });
  await page.goto(link);
  await page.getByRole('link', { name: 'Workers' }).click();
  await expect(page.getByText(/Kubernetes · k8s-exec/).first()).toBeVisible();
  await expect(page.getByText('Current Kubernetes workloads').first()).toBeVisible();
  // Real running Jobs and an unschedulable one with the scheduler's message.
  await expect(page.getByText(/unschedulable/i).first()).toBeVisible({ timeout: 180_000 });
  await expect(page.getByText(/Insufficient cpu/).first()).toBeVisible({ timeout: 180_000 });
  await expect(page.getByText(/running/).first()).toBeVisible();
  await expect(page.getByText(/Kubernetes scheduling/).first()).toBeVisible();
  await theme(page, 'dark');
  await shot(page, '01-workers-kubernetes-dark');
  await theme(page, 'light');
  await shot(page, '02-workers-kubernetes-light');
  await theme(page, 'dark');
});
