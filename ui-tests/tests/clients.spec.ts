import { createClientViaUI, expect, loginAsAdmin, randomMAC, test, uniqueSuffix } from './helpers';

test('create a client, open its detail page and preview its boot menu', async ({ page }) => {
  await loginAsAdmin(page);
  const mac = randomMAC();
  const name = `ui-client-${uniqueSuffix()}`;
  await createClientViaUI(page, mac, name);

  await page.locator('#clients-table tr.row-clickable', { hasText: mac }).first().click();
  await expect(page.locator('#client-detail-tab')).toBeVisible();
  await expect.poll(() => decodeURIComponent(page.url())).toContain(`#clients/${mac}`);
  await expect(page.locator('#client-detail-header')).toContainText(name);
  await expect(page.locator('#client-detail-header')).toContainText(mac);
  await expect(page.locator('#client-detail-overview')).not.toBeEmpty();
  await expect(page.locator('#client-detail-provisioning')).not.toBeEmpty();
  await expect(page.locator('#client-detail-timeline')).not.toBeEmpty();

  await page.locator('#client-detail-actions button', { hasText: 'Preview Menu' }).click();
  await expect(page.locator('#menu-preview-modal')).toBeVisible();
  await expect(page.locator('#menu-preview-script')).toContainText('#!ipxe');
  await expect(page.locator('#menu-preview-summary')).toContainText(mac);
});

test('PXE Debug can inspect an attempt for an undiscovered client', async ({ page }) => {
  const mac = '02:00:00:02:00:05';
  const time = '2026-12-11T20:45:00Z';
  await page.route('**/api/clients/pxe-attempts?*', route => {
    expect(new URL(route.request().url()).searchParams.get('mac')).toBe(mac);
    return route.fulfill({
      json: { success: true, data: [{
        id: 1, start: time,
        last: { time, title: 'Bootloader transfer failed', status: 'failed' },
        stages: [
          { time, title: 'DHCP boot information sent', status: 'ok' },
          { time, title: 'Bootloader transfer failed', detail: 'TFTP undionly.kpxe', status: 'failed' },
        ],
      }] },
    });
  });

  await loginAsAdmin(page);
  await page.locator('[data-tab="pxe-debug"]').click();
  await page.getByLabel('Client MAC', { exact: true }).fill(mac);
  await page.getByRole('button', { name: 'Show recent attempts' }).click();
  const attempts = page.locator('#pxe-attempts');
  await expect(attempts.locator('.pxe-attempt > strong').getByText('Bootloader transfer failed', { exact: true })).toBeVisible();
  await attempts.getByText('Observed stages').click();
  await expect(attempts.getByText('DHCP boot information sent')).toBeVisible();
  await expect(attempts.getByText('TFTP undionly.kpxe')).toBeVisible();
});

test('empty Next Boot selection cannot clear an action or wake a client', async ({ page }) => {
  await loginAsAdmin(page);
  const mac = randomMAC();
  await createClientViaUI(page, mac, `ui-empty-boot-${uniqueSuffix()}`);
  await page.locator('#clients-table tr.row-clickable', { hasText: mac }).first().click();
  const calls: string[] = [];
  await page.route(/\/api\/clients\/(next-boot|wake)/, route => {
    calls.push(route.request().url());
    return route.fulfill({ json: { success: false } });
  });
  await page.locator('#client-detail-actions button', { hasText: 'Next Boot' }).click();
  const modal = page.locator('#next-boot-modal');
  await expect(modal).toBeVisible();
  await modal.locator('select').selectOption([]);
  for (const name of ['Set Next Boot', 'Set & Wake']) {
    await modal.getByRole('button', { name, exact: true }).click();
    await expect(page.getByText('Select an enabled boot image or SAN target first.').first()).toBeVisible();
  }
  expect(calls).toEqual([]);
});

test('legacy bootfile preference persists independently of option 43', async ({ page }) => {
  await loginAsAdmin(page);
  const mac = randomMAC();
  await createClientViaUI(page, mac, `legacy-${uniqueSuffix()}`);
  await page.locator('#clients-table tr.row-clickable', { hasText: mac }).first().click();
  const edit = page.locator('#client-detail-actions').getByRole('button', { name: 'Edit', exact: true });
  await edit.click();
  const omit = page.locator('#edit-client-no-bootfile-option');
  await expect(omit).not.toBeChecked();
  await omit.check();
  await page.locator('#edit-client-form button[type=submit]').click();
  await expect(page.locator('#edit-client-modal')).toBeHidden();
  await edit.click();
  await expect(omit).toBeChecked();
  await expect(page.locator('#edit-client-no-vendor-option')).not.toBeChecked();
});

test('compatibility profile, trial and independent DHCP overrides persist', async ({ page }) => {
  await loginAsAdmin(page);
  const mac = randomMAC();
  await createClientViaUI(page, mac, `vintage-${uniqueSuffix()}`);
  await page.locator('#clients-table tr.row-clickable', { hasText: mac }).first().click();
  const edit = page.locator('#client-detail-actions').getByRole('button', { name: 'Edit', exact: true });
  await edit.click();
  await page.locator('#pxe-profile').selectOption('vintage');
  await page.locator('#pxe-trial').selectOption('native');
  await page.locator('[name="pxe_no97"]').check();
  await page.locator('#edit-client-form button[type=submit]').click();
  await expect(page.locator('#edit-client-modal')).toBeHidden();
  await edit.click();
  await expect(page.locator('#pxe-profile')).toHaveValue('vintage');
  await expect(page.locator('#pxe-trial')).toHaveValue('native');
  await expect(page.locator('[name="pxe_no97"]')).toBeChecked();
  const saved = page.waitForRequest(r => r.method() === 'PUT' && r.url().includes('/api/clients?mac='));
  await page.locator('#edit-client-form [name="description"]').fill('Unrelated edit');
  await page.locator('#edit-client-form button[type=submit]').click();
  expect((await saved).postDataJSON()).not.toHaveProperty('pxe_trial');
});

test('hardware distinguishes CPU capability from firmware and gives safe PXE advice', async ({ page }) => {
  await loginAsAdmin(page);
  const mac = randomMAC();
  await createClientViaUI(page, mac, 'compat-' + uniqueSuffix());
  await page.route('**/api/clients/inventory?*', route => route.fulfill({json: {
    success: true, data: {platform: 'efi', buildarch: 'i386', cpu: 'PAE=yes LM=yes', memory: 384 * 1024 ** 2}
  }}));
  await page.locator('#clients-table tr.row-clickable', { hasText: mac }).first().click();
  const hw = page.locator('#client-detail-hardware');
  for (const text of ['UEFI IA32', '64-bit x86', 'PAE yes', '384', 'Low memory', '32-bit UEFI']) await expect(hw).toContainText(text);
  const profiles = await page.evaluate(() => [0,6,15,7,16,11,19,undefined].map(arch =>
    (window as any).pxeAdvice([{arch, title:'Bootloader transfer failed', detail:'TFTP bootimus.efi'}])[1] || null));
  expect(profiles).toEqual(['vintage','ia32','ia32','snp','snp',null,null,null]);
});

test('compatibility wizard is opt-in and shares pause, retry and cancel across panels', async ({page}) => {
  await loginAsAdmin(page);
  const mac = randomMAC();
  await createClientViaUI(page, mac, 'wizard-' + uniqueSuffix());
  await page.locator('#clients-table tr.row-clickable', {hasText:mac}).first().click();
  const client = page.locator('#client-wizard');
  await client.getByText('Start Compatibility Wizard').click();
  await client.getByText('Pause', {exact:true}).click();
  await expect(client.getByText('Resume')).toBeVisible();
  await page.locator('[data-tab="pxe-debug"]').click();
  await page.getByLabel('Client MAC', {exact:true}).fill(mac);
  await page.getByRole('button',{name:'Show recent attempts'}).click();
  const debug = page.locator('#debug-wizard');
  await debug.getByText('Resume').click();
  await debug.getByText('Retry current profile').click();
  await expect(debug).toContainText('Waiting to repeat');
  await debug.getByText('Cancel', {exact:true}).click();
  await expect(debug.getByText('Start Compatibility Wizard')).toBeVisible();
});
