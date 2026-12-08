import { expect, loginAsAdmin, openTab, test } from './helpers';

for (const viewport of [{ width: 390, height: 740 }, { width: 1024, height: 600 }]) {
  test(`Kubernetes node images stay visible without zooming at ${viewport.width}px`, async ({ page }) => {
    await page.setViewportSize(viewport);
    await page.route('**/api/node-images', route => route.fulfill({
      json: { success: true, data: [{ id: 1, name: 'Talos test image', provider: 'talos', version: 'v1.10.0', downloaded: true }] },
    }));
    await page.addInitScript(() => localStorage.setItem('bootimus_theme', 'dark'));
    await loginAsAdmin(page);
    await openTab(page, 'clusters');

    await expect(page.getByRole('cell', { name: 'Talos test image' })).toBeInViewport();
    const tab = page.locator('#clusters-tab');
    await expect(tab).toHaveCSS('overflow-y', 'auto');
    await expect(tab).toHaveCSS('color-scheme', 'dark');
    await expect(tab).not.toHaveCSS('scrollbar-color', 'auto');
    const nodes = tab.getByRole('heading', { name: 'Cluster Nodes' });
    await nodes.scrollIntoViewIfNeeded();
    await expect(nodes).toBeInViewport();
  });
}

test('an ISO properties request can fail without logging out a valid session', async ({ page }) => {
  const filename = 'session-test.iso';
  const name = 'Session test image';
  await page.route(/\/api\/images$/, route => route.fulfill({
    json: { success: true, data: [{ name, filename, distro: 'debian', boot_method: 'kernel', extracted: true }] },
  }));
  await page.route('**/api/images/boot-candidates?*', route => route.fulfill({
    status: 401, json: { success: false, error: 'Image request unauthorized' },
  }));
  await loginAsAdmin(page);
  await openTab(page, 'images');
  const rejectedRequest = page.waitForResponse(response => response.url().includes('/api/images/boot-candidates?'));
  await page.locator('#images-table').getByRole('cell', { name, exact: true }).click();

  expect((await rejectedRequest).status()).toBe(401);
  await expect(page.locator('#image-properties-modal')).toBeVisible();
  await expect(page.locator('#login-screen')).toBeHidden();
  expect(await page.evaluate(() => localStorage.getItem('bootimus_token'))).toBeTruthy();
});

test('boot readiness accepts manual SBC specs and shows the warnings', async ({ page }) => {
  const filename = 'ubuntu-desktop-amd64.iso';
  const name = 'Ubuntu Desktop';
  await page.route(/\/api\/images$/, route => route.fulfill({
    json: { success: true, data: [{ name, filename, distro: 'ubuntu', boot_method: 'kernel' }] },
  }));
  await page.route('**/api/images/boot-readiness?*', route => {
    const params = new URL(route.request().url()).searchParams;
    expect(params.get('filename')).toBe(filename);
    const data = params.get('arch') === 'arm64' && params.get('ram_gib') === '2'
      ? [
          { label: 'Architecture', level: 'warning', message: 'Image filename indicates x86-64, but the client is ARM64.' },
          { label: 'Memory', level: 'warning', message: 'The 6.00 GiB ISO will not fit in 2.00 GiB of client RAM.' },
        ]
      : [{ label: 'Memory', level: 'info', message: 'This mode loads the ISO into RAM.' }];
    return route.fulfill({ json: { success: true, data } });
  });
  await loginAsAdmin(page);
  await openTab(page, 'images');
  await page.locator('#images-table').getByRole('cell', { name, exact: true }).click();
  const modal = page.locator('#image-properties-modal');
  await modal.getByRole('button', { name: 'Check Boot Readiness' }).click();
  await expect(modal.getByText('This mode loads the ISO into RAM.', { exact: false })).toBeVisible();
  await modal.getByRole('combobox', { name: 'Architecture', exact: true }).selectOption('arm64');
  await modal.getByRole('spinbutton', { name: 'RAM (GiB)', exact: true }).fill('2');
  await modal.getByRole('button', { name: 'Run Check' }).click();
  await expect(modal.getByText('Architecture warning')).toBeVisible();
  await expect(modal.getByText('Memory warning')).toBeVisible();
  await expect(modal.getByText('2.00 GiB of client RAM.', { exact: false })).toBeVisible();
});

test('an earlier readiness response cannot replace the result after reopening an image', async ({ page }) => {
  const filename = 'readiness-race-amd64.iso';
  const name = 'Readiness race image';
  await page.route(/\/api\/images$/, route => route.fulfill({
    json: { success: true, data: [{ name, filename, distro: 'ubuntu', boot_method: 'kernel' }] },
  }));

  let releaseFirst!: () => void;
  const firstMayFinish = new Promise<void>(resolve => { releaseFirst = resolve; });
  let firstArrived!: () => void;
  const firstRequest = new Promise<void>(resolve => { firstArrived = resolve; });
  let requests = 0;
  await page.route('**/api/images/boot-readiness?*', async route => {
    const number = ++requests;
    if (number === 1) {
      firstArrived();
      await firstMayFinish;
    }
    await route.fulfill({
      json: { success: true, data: [{ label: 'Memory', level: 'info', message: `Result ${number}` }] },
    });
  });

  try {
    await loginAsAdmin(page);
    await openTab(page, 'images');
    const row = page.locator('#images-table').getByRole('cell', { name, exact: true });
    const modal = page.locator('#image-properties-modal');
    const check = modal.getByRole('button', { name: 'Check Boot Readiness' });
    await row.click();
    await check.click();
    await firstRequest;
    await modal.getByRole('button', { name: 'Cancel', exact: true }).click();

    await row.click();
    await check.click();
    await expect(modal.getByText('Result 2')).toBeVisible();
    const settled = page.waitForResponse(response => response.url().includes('/api/images/boot-readiness?'));
    releaseFirst();
    await settled;
    await expect(modal.getByText('Result 2')).toBeVisible();
  } finally {
    releaseFirst();
  }
});

test('the image list stays scrolled during extraction and after it completes', async ({ page }) => {
  const images = Array.from({ length: 40 }, (_, i) => {
    const number = String(i).padStart(2, '0');
    return { name: `Test ISO ${number}`, filename: `test-${number}.iso`, size: 1024, boot_method: 'sanboot' };
  });
  const image = images[0];
  let finishExtraction!: () => void;
  const extractionDone = new Promise<void>(resolve => { finishExtraction = resolve; });
  let extracted = false;
  let extracting = false;
  let polls = 0;

  await page.route(/\/api\/images$/, route => route.fulfill({
    json: { success: true, data: extracted
      ? [{ ...image, extracted: true, boot_method: 'kernel' }, ...images.slice(1)]
      : images },
  }));
  await page.route('**/api/images/recommended-settings?*', async route => {
    extracting = true;
    await extractionDone;
    extracting = false;
    extracted = true;
    await route.fulfill({ json: { success: true } });
  });
  await page.route('**/api/images/jobs', route => route.fulfill({
    json: { success: true, data: { operations: extracting
      ? { [image.filename]: { status: 'running', percent: 50, stage: `Extracting files (${++polls})` } }
      : {} } },
  }));

  try {
    await loginAsAdmin(page);
    await openTab(page, 'images');
    const scroller = page.locator('#images-table .table-scroll');
    const row = scroller.getByRole('row').filter({ hasText: image.filename });
    await row.getByRole('cell', { name: image.name, exact: true }).click();
    const modal = page.locator('#image-properties-modal');
    await modal.getByRole('button', { name: 'Apply Recommended Settings', exact: true }).click();
    await expect(modal.locator('#image-props-progress-text')).toHaveText(/Applying recommended settings|Extracting files/);
    await modal.getByRole('button', { name: 'Cancel', exact: true }).click();

    const progress = row.locator('.progress-text');
    await expect(progress).toHaveText(/Extracting files/);
    await page.reload();
    await openTab(page, 'images');
    await expect(progress).toHaveText(/Extracting files/);
    const scrollTop = await scroller.evaluate(element => {
      element.scrollTop = 300;
      return element.scrollTop;
    });
    expect(scrollTop).toBeGreaterThan(0);

    const stage = await progress.textContent();
    await expect(progress).not.toHaveText(stage!);
    expect(await scroller.evaluate(element => element.scrollTop)).toBe(scrollTop);

    finishExtraction();
    await expect(row.getByText('Kernel', { exact: true })).toBeVisible();
    expect(await scroller.evaluate(element => element.scrollTop)).toBe(scrollTop);
  } finally {
    finishExtraction();
  }
});

test('concurrent ISO downloads retain independent progress across closing and reloading', async ({ page }) => {
  const downloads = new Map<string, { filename: string; url: string; status: string; percentage: number; total_bytes: number }>();
  await page.route('**/api/images/download', route => {
    const { url } = route.request().postDataJSON();
    const filename = new URL(url).pathname.slice(1);
    downloads.set(filename, { filename, url, status: 'downloading', percentage: downloads.size ? 41 : 12, total_bytes: 100 });
    return route.fulfill({ status: 202, json: { success: true, data: { filename } } });
  });
  await page.route('**/api/images/jobs', route => route.fulfill({
    json: { success: true, data: { operations: {}, downloads: [...downloads.values()] } },
  }));
  await page.route('**/api/downloads/failed', route => {
    expect(route.request().method()).toBe('DELETE');
    for (const [filename, job] of downloads) {
      if (job.status === 'error') downloads.delete(filename);
    }
    return route.fulfill({ json: { success: true } });
  });
  await loginAsAdmin(page);
  await openTab(page, 'images');
  const modal = page.locator('#download-modal');
  await page.getByRole('button', { name: 'Download ISO', exact: true }).click();
  for (const filename of ['first.iso', 'second.iso']) {
    await modal.locator('input[name="url"]').fill(`https://example.test/${filename}`);
    await modal.getByRole('button', { name: 'Start Download' }).click();
    await expect(modal.locator('#download-modal-list')).toContainText(filename);
  }
  await modal.getByRole('button', { name: 'Done', exact: true }).click();
  await expect(modal).toBeHidden();
  const panel = page.locator('#image-downloads-panel');
  const first = panel.locator('.image-download-row').filter({ hasText: 'first.iso' });
  const second = panel.locator('.image-download-row').filter({ hasText: 'second.iso' });
  await expect(first).toContainText('12.0%');
  await expect(second).toContainText('41.0%');

  await page.reload();
  await openTab(page, 'images');
  await expect(first).toBeVisible();
  await expect(second).toBeVisible();
  downloads.get('first.iso')!.status = 'completed';
  downloads.get('second.iso')!.percentage = 52;
  await expect(first).toContainText('Downloaded');
  await expect(second).toContainText('52.0%');

  downloads.set('failed.iso', { filename: 'failed.iso', url: 'https://example.test/failed.iso', status: 'error', percentage: 0, total_bytes: 0 });
  await expect(panel).toContainText('failed.iso');
  await panel.getByRole('button', { name: 'Clear Failed Downloads' }).click();
  await expect(panel).not.toContainText('failed.iso');
  await expect(first).toContainText('Downloaded');
  await expect(second).toContainText('52.0%');
  await page.reload();
  await openTab(page, 'images');
  await expect(first).toBeVisible();
  await expect(panel).not.toContainText('failed.iso');
  await expect(panel.getByRole('button', { name: 'Clear Failed Downloads' })).toBeHidden();
});

test('a rejected session still returns to the login screen', async ({ page }) => {
  await loginAsAdmin(page);
  for (const path of ['me', 'scan']) {
    await page.route(`**/api/${path}`, route => route.fulfill({
      status: 401, json: { success: false, error: 'Invalid or expired token' },
    }));
  }
  await page.locator('.sidebar-nav [data-tab="images"]').click();
  await page.locator('#images-tab').getByRole('button', { name: 'Scan for ISOs', exact: true }).click();
  await expect(page.locator('#login-screen')).toBeVisible();
  expect(await page.evaluate(() => localStorage.getItem('bootimus_token'))).toBeNull();
});

test('Proxmox VE and Backup Server images show the bundled logo', async ({ page }) => {
  const images = [
    { name: 'Proxmox VE', filename: 'proxmox-ve_9.2-1.iso' },
    { name: 'Proxmox Backup Server', filename: 'proxmox-backup-server_4.2-1.iso' },
  ];
  await page.route(/\/api\/images$/, route => route.fulfill({
    json: {
      success: true,
      data: images.map(image => ({ ...image, distro: 'proxmox', boot_method: 'kernel', extracted: true })),
    },
  }));
  await loginAsAdmin(page);
  await openTab(page, 'images');

  const table = page.locator('#images-table');
  const logos = table.getByRole('img', { name: 'proxmox', exact: true });
  await expect(logos).toHaveCount(images.length);
  for (const logo of await logos.all()) {
    await expect(logo).toHaveAttribute('src', '/distros/proxmox.svg');
    await expect.poll(() => logo.evaluate((img: HTMLImageElement) => img.naturalWidth)).toBeGreaterThan(0);
  }

  await table.getByRole('cell', { name: images[0].name, exact: true }).click();
  const modalLogo = page.locator('#image-props-logo');
  await expect(modalLogo).toBeVisible();
  await expect(modalLogo).toHaveAttribute('src', '/distros/proxmox.svg');
  await expect.poll(() => modalLogo.evaluate((img: HTMLImageElement) => img.naturalWidth)).toBeGreaterThan(0);
});

test('Get Images offers official Debian, Fedora, Kali and Proxmox downloads', async ({ page }) => {
  await loginAsAdmin(page);
  await openTab(page, 'images');
  await page.getByRole('button', { name: 'Get Images', exact: true }).click();
  const catalogue = page.locator('#get-images-list');
  await expect(catalogue.locator('#get-iso-url-debian-1')).toHaveValue(
    'https://cdimage.debian.org/debian-cd/13.8.0/amd64/iso-cd/debian-13.8.0-amd64-netinst.iso',
  );
  await expect(catalogue.locator('#get-iso-url-fedora-0')).toHaveValue(
    'https://download.fedoraproject.org/pub/fedora/linux/releases/45/Workstation/x86_64/iso/Fedora-Workstation-Live-45-1.4.x86_64.iso',
  );
  await expect(catalogue.locator('#get-iso-url-fedora-1')).toHaveValue(
    'https://download.fedoraproject.org/pub/fedora/linux/releases/45/Server/x86_64/iso/Fedora-Server-dvd-x86_64-45-1.4.iso',
  );
  await expect(catalogue.locator('#get-iso-url-kali-0')).toHaveValue(
    'https://cdimage.kali.org/kali-2026.3/kali-linux-2026.3-installer-amd64.iso',
  );
  await expect(catalogue.locator('#get-iso-url-proxmox-0')).toHaveValue(
    'https://enterprise.proxmox.com/iso/proxmox-ve_9.2-1.iso',
  );
  await page.locator('#get-iso-filter').fill('Proxmox Backup Server');
  await expect(catalogue.locator('#get-iso-url-proxmox-2')).toHaveValue(
    'https://enterprise.proxmox.com/iso/proxmox-backup-server_4.2-1.iso',
  );
  await expect(catalogue.locator('#get-iso-url-proxmox-3')).toHaveValue(
    'https://enterprise.proxmox.com/iso/proxmox-backup-server_3.4-1.iso',
  );
});
