import { expect, loginAsAdmin, openTab, randomMAC, test } from './helpers';

test('theme drafts update the visual preview and only save on request', async ({ page }) => {
  await loginAsAdmin(page);
  await openTab(page, 'boot-menu');
  const settings = page.locator('#theme-form');
  const title = settings.getByLabel('Menu Title', { exact: true });
  await expect(title).not.toHaveValue('');
  const savedTitle = await title.inputValue();

  // Other tests may have uploaded public images to this shared server.
  const mac = randomMAC();
  const created = await page.evaluate(async mac => {
    const response = await (window as any).authFetch('/api/clients', {
      method: 'POST', headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ mac_address: mac, show_public_images: false }),
    });
    return response.ok;
  }, mac);
  expect(created).toBe(true);
  await page.locator('#menu-preview-mac').fill(mac);
  await page.getByRole('button', { name: 'Preview Menu', exact: true }).click();
  const preview = page.locator('#menu-preview-inline');
  await expect(preview.getByRole('heading', { name: savedTitle })).toBeVisible();
  await expect(preview.getByText('No installer images are available to this client.')).toBeVisible();

  const changed = 'Preview Test Menu';
  await title.fill(changed);
  await settings.getByLabel('Color preset').selectOption('amber');
  await settings.getByLabel('Hide ISO sizes').check();
  await expect(preview.getByRole('heading', { name: changed })).toBeVisible();
  await expect(preview.locator('#menu-preview-console')).toHaveCSS('background-color', 'rgb(22, 17, 10)');

  const local = preview.getByRole('button', { name: 'Boot from Local Disk (default)' });
  await local.focus();
  await local.press('ArrowDown');
  await expect(preview.getByRole('button', { name: 'Drop to iPXE shell' })).toBeFocused();
  await page.keyboard.press('Enter');
  await expect(preview.getByText('Selected: Drop to iPXE shell · Preview only')).toBeVisible();
  await preview.getByRole('button', { name: 'Script', exact: true }).click();
  await expect(preview.locator('pre')).toContainText('menu Preview Test Menu');
  await expect(preview.locator('pre')).toContainText('colour --basic 3');

  const stored = await page.evaluate(async () => {
    const token = localStorage.getItem('bootimus_token');
    const response = await fetch('/api/theme', { headers: { Authorization: `Bearer ${token}` } });
    return (await response.json()).data.title;
  });
  expect(stored).toBe(savedTitle);

  await settings.getByRole('button', { name: 'Save', exact: true }).click();
  await expect(page.getByText('Theme saved successfully')).toBeVisible();
  await page.evaluate(async mac => {
    await (window as any).authFetch('/api/clients?mac=' + encodeURIComponent(mac), { method: 'DELETE' });
  }, mac);
  await page.reload();
  await openTab(page, 'boot-menu');
  await expect(title).toHaveValue(changed);
  await expect(settings.getByLabel('Hide ISO sizes')).toBeChecked();
  await expect(settings.getByLabel('Color preset')).toHaveValue('amber');
});

test('keyboard navigation opens recovery tools and returns to the main menu', async ({ page }) => {
  await page.route('**/api/clients/menu-preview?*', route => route.fulfill({
    json: {
      success: true,
      data: {
        mac: 'unknown',
        kind: 'menu',
        script: '#!ipxe\n',
        menu: {
          initial: 'start',
          screens: [
            { id: 'start', title: 'PXE', default: 'local', timeout_ms: 30000,
              items: [{ id: 'iso1', label: 'Ubuntu' }, { id: 'tools', label: 'Recovery Tools >>' }, { id: 'local', label: 'Boot from Local Disk' }] },
            { id: 'tools', title: 'PXE - Recovery Tools', timeout_ms: 0,
              items: [{ id: 'tool-rescuezilla', label: 'Rescuezilla' }, { id: 'start', label: 'Back to main menu' }] },
          ],
        },
      },
    },
  }));
  await loginAsAdmin(page);
  await openTab(page, 'boot-menu');
  await page.getByRole('button', { name: 'Preview Menu', exact: true }).click();

  const preview = page.locator('#menu-preview-inline');
  await expect(preview.getByRole('heading', { name: 'PXE', exact: true })).toBeVisible();
  const local = preview.getByRole('button', { name: 'Boot from Local Disk (default)' });
  await local.focus();
  await local.press('ArrowUp');
  await expect(preview.getByRole('button', { name: 'Recovery Tools >>' })).toBeFocused();
  await page.keyboard.press('Enter');
  await expect(preview.getByRole('heading', { name: 'PXE - Recovery Tools' })).toBeVisible();
  await expect(preview.getByRole('button', { name: 'Rescuezilla' })).toBeFocused();
  await page.keyboard.press('Escape');
  await expect(preview.getByRole('heading', { name: 'PXE', exact: true })).toBeVisible();
  await expect(local).toBeFocused();
});
