// SPDX-License-Identifier: AGPL-3.0-only
//
// Browser tests of the panel in a VM that KEEP=1 SCRIPT=accept.sh left
// running (see run.sh next to this file). They run one after another: they
// share one panel and change it.
import { defineConfig, devices } from '@playwright/test'

export default defineConfig({
  testDir: './specs',
  outputDir: './out/results',
  fullyParallel: false,
  workers: 1,
  retries: 0,
  // QEMU emulates the VM in software: the panel answers slowly.
  timeout: 10 * 60_000,
  expect: { timeout: 30_000 },
  reporter: [['list'], ['html', { outputFolder: './out/report', open: 'never' }]],
  use: {
    baseURL: process.env.CAIRN_URL ?? 'https://127.0.0.1:28443',
    ignoreHTTPSErrors: true,
    actionTimeout: 30_000,
    navigationTimeout: 60_000,
    screenshot: 'only-on-failure',
    trace: 'retain-on-failure',
    viewport: { width: 1440, height: 900 },
  },
  projects: [{ name: 'chromium', use: { ...devices['Desktop Chrome'], viewport: { width: 1440, height: 900 } } }],
})
