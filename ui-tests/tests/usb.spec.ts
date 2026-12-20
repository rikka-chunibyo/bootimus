import { readFile } from 'node:fs/promises';
import { expect, loginAsAdmin, openTab, test } from './helpers';

test('USB generator downloads a disk with the selected boot endpoint', async ({ page }) => {
  await loginAsAdmin(page);
  await openTab(page, 'settings');
  const form = page.locator('#usb-bootstrap');
  await expect(form.getByLabel('HTTP port')).toHaveValue('18080');
  await form.getByLabel('Boot server').fill('boot.lan');
  await form.getByLabel('HTTP port').fill('9000');
  const pending = page.waitForEvent('download');
  await form.getByRole('button').click();
  const download = await pending;
  expect(download.suggestedFilename()).toBe('bootimus-usb.img');
  const disk = await readFile(await download.path());
  expect(disk.length).toBe(16 * 1024 * 1024);
  expect(disk.includes('set target boot.lan:9000\n')).toBe(true);
  await expect(page.locator('#usb-status')).toContainText('boot.lan:9000');
  await form.getByLabel('Boot server').fill('http://bad');
  await form.getByRole('button').click();
  await expect(page.locator('#usb-status')).toContainText('Download failed');
  await expect(form.getByRole('button')).toBeEnabled();
});
