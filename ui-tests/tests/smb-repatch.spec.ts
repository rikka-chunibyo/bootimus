import { expect, loginAsAdmin, openTab, test, uniqueSuffix } from './helpers';
import type { Page } from '@playwright/test';

async function api(page: Page, method: string, path: string, body?: unknown) {
  return page.evaluate(async ({ method, path, body }) => {
    const response = await (window as any).authFetch('/api/' + path, {
      method, headers: { 'Content-Type': 'application/json' },
      body: body === undefined ? undefined : JSON.stringify(body),
    });
    const result = await response.json();
    if (!result.success) throw new Error(result.error);
    return result.data;
  }, { method, path, body });
}

for (const scenario of ['same folder', 'different folder', 'missing file', 'cleared assignment', 'file list unavailable', 'save rejected']) {
  test(`Save & Re-patch preserves the answer file: ${scenario}`, async ({ page }) => {
    await loginAsAdmin(page);
    const suffix = uniqueSuffix();
    const filename = `repatch-${suffix}.iso`;
    const answer = `answer-${suffix}.xml`;
    const distro = scenario === 'different folder' ? 'windows7' : 'windows';
    const path = `${distro}/${answer}`;
    await api(page, 'POST', 'autoinstall-files/save', {
      distro, filename: answer, content: '<unattend><ComputerName>{{HOSTNAME}}</ComputerName></unattend>',
    });
    await openTab(page, 'images');
    await page.getByRole('button', { name: 'Upload ISO', exact: true }).click();
    await page.locator('#file-input').setInputFiles({ name: filename, mimeType: 'application/octet-stream', buffer: Buffer.alloc(4096) });
    const uploaded = page.waitForResponse(r => r.url().includes('/api/images/upload') && r.request().method() === 'POST');
    await page.locator('#upload-form button[type="submit"]').click();
    expect((await uploaded).ok()).toBeTruthy();
    await api(page, 'PUT', `images?filename=${filename}`, { distro: 'windows', boot_method: 'kernel', auto_install_file: path });
    if (scenario === 'missing file') await api(page, 'DELETE', `autoinstall-files/delete?distro=${distro}&filename=${answer}`);
    let patches = 0;
    await page.route('**/api/images/patch-smb?*', async route => {
      patches++;
      await route.fulfill({ json: { success: true } });
    });
    if (scenario === 'file list unavailable') {
      let lists = 0;
      await page.route('**/api/autoinstall-files', async route => {
        if (lists++ === 0) await route.fulfill({ status: 503, json: { success: false, error: 'Library unavailable' } });
        else await route.continue();
      });
    }
    if (scenario === 'save rejected') {
      await page.route('**/api/images?filename=*', async route => {
        if (route.request().method() === 'PUT') {
          await route.fulfill({ status: 400, json: { success: false, error: 'Save rejected' } });
        } else await route.continue();
      });
    }
    try {
      await page.evaluate(async ({ filename, clear }) => {
        await (window as any).loadImages();
        await (window as any).showImagePropertiesModal(filename);
        if (clear) (document.getElementById('image-props-autoinstall-file') as HTMLSelectElement).value = '';
        await (window as any).saveAndRepatchFromProperties();
      }, { filename, clear: scenario === 'cleared assignment' });
      const image = await api(page, 'GET', `images?filename=${filename}`);
      expect(image.auto_install_file || '').toBe(scenario === 'cleared assignment' ? '' : path);
      expect(image.auto_install_enabled).toBe(scenario !== 'cleared assignment');
      expect(patches).toBe(['file list unavailable', 'save rejected'].includes(scenario) ? 0 : 1);
    } finally {
      await page.unrouteAll({ behavior: 'wait' });
      await api(page, 'DELETE', `images?filename=${filename}&delete_file=true`);
      await api(page, 'DELETE', `autoinstall-files/delete?distro=${distro}&filename=${answer}`);
    }
  });
}

test('stale SMB address appears in the image list and above the properties tabs', async ({ page }) => {
  const image = {
    name: 'Windows stale test', filename: 'win11-stale.iso', distro: 'windows',
    extracted: true, boot_method: 'kernel', smb_install_enabled: true, smb_needs_repatch: true,
    smb_stale_server: '10.0.1.42', smb_current_server: '10.0.1.37',
  };
  await page.route(/\/api\/images$/, route => route.fulfill({ json: { success: true, data: [image] } }));
  await loginAsAdmin(page);
  await openTab(page, 'images');
  const row = page.locator('#images-table tr.row-clickable', { hasText: image.filename });
  await expect(row).toContainText('Stale SMB address');
  await row.click();
  const warning = page.locator('#image-props-warn-repatch');
  await expect(warning).toBeVisible();
  await expect(warning).toContainText(image.smb_stale_server);
  await expect(warning).toContainText(image.smb_current_server);
  await expect(warning.getByRole('button')).toBeVisible();
});

test('accepted SMB rebuild stays visible across reload and clears on completion', async ({ page }) => {
  const filename = 'windows-rebuild.iso';
  const image = { filename, name: 'Windows rebuild', distro: 'windows', extracted: true, boot_method: 'kernel' };
  let running = false;
  await page.route(/\/api\/images$/, route => route.fulfill({ json: { success: true, data: [image] } }));
  await page.route('**/api/images/jobs', route => route.fulfill({ json: { success: true, data: {
    operations: running ? { [filename]: { status: 'running', stage: 'Rebuilding boot.wim' } } : {},
  } } }));
  await page.route('**/api/images/patch-smb?*', route => {
    running = route.request().headers().prefer === 'respond-async';
    return route.fulfill({ status: 202, headers: { 'Preference-Applied': 'respond-async' }, json: { success: true } });
  });
  await loginAsAdmin(page);
  await openTab(page, 'images');
  const row = page.locator('#images-table tr.row-clickable', { hasText: filename });
  await row.click();
  await page.evaluate(() => (window as any).patchSmbFromProperties());
  await expect(row).toContainText('Rebuilding boot.wim');
  await page.reload();
  await openTab(page, 'images');
  await expect(row).toContainText('Rebuilding boot.wim');
  running = false;
  await expect(row).not.toContainText('Rebuilding boot.wim');
});

test('queued work is visible on other tabs, survives refresh and finishes without a full scan', async ({ page }) => {
  const filename = 'queue-test.iso';
  let state = 'queued';
  const image = { filename, name: 'Queue test', distro: 'ubuntu', boot_method: 'kernel' };
  await page.route(/\/api\/images$/, route => route.fulfill({ json: { success: true, data: [image] } }));
  await page.route('**/api/images/jobs', route => route.fulfill({ json: { success: true, data: { operations: {
    [filename]: { status: state, stage: state === 'queued' ? 'Queued · Scanning ISO' : 'Extracting', percent: 38 },
  } } } }));
  await loginAsAdmin(page);
  const activity = page.locator('#image-activity');
  await expect(activity).toContainText('Queued');
  await openTab(page, 'images');
  await page.locator('#images-table tr.row-clickable', { hasText: filename }).click();
  await expect(page.locator('#image-props-recommended-btn')).toBeDisabled();
  await page.locator('#image-properties-modal').getByRole('button', { name: 'Cancel', exact: true }).click();
  await openTab(page, 'clients');
  await page.reload();
  await openTab(page, 'clients');
  await expect(activity).toContainText(filename);
  state = 'running';
  await expect(activity.locator('summary')).toContainText('38%');
  const refreshed = page.waitForRequest(req => req.url().endsWith('/api/images') && req.headers()['x-bootimus-list'] === 'cached');
  state = 'done';
  await refreshed;
  await expect(activity).toBeHidden();
  await expect(page.locator('#clients-tab')).toHaveClass(/active/);
});
