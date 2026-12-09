const { test, expect } = require('@playwright/test');
const { spawn } = require('node:child_process');
const { randomBytes } = require('node:crypto');
const { once } = require('node:events');
const { mkdtemp, readFile, rm } = require('node:fs/promises');
const { createServer } = require('node:net');
const { tmpdir } = require('node:os');
const { join } = require('node:path');

async function reservePort() {
    const listener = createServer().listen(0, '127.0.0.1');
    await once(listener, 'listening');
    return listener;
}

test('live console logs in, uploads, lists and downloads an object', async ({ page, request }) => {
    const binary = process.env.STIVA_BROWSER_BINARY;
    test.skip(!binary, 'Set STIVA_BROWSER_BINARY to the absolute path of a built Stiva binary');
    const [s3, console] = await Promise.all([reservePort(), reservePort()]);
    const s3Port = String(s3.address().port);
    const consolePort = String(console.address().port);
    s3.close();
    console.close();
    const data = await mkdtemp(join(tmpdir(), 'stiva-browser-'));
    const accessKey = 'browser-test';
    const secret = randomBytes(32).toString('hex');
    const env = Object.fromEntries(
        Object.entries(process.env).filter(([name]) => !name.startsWith('STIVA_')),
    );
    const server = spawn(binary, [], {
        cwd: data,
        env: {
            ...env,
            STIVA_DATA_DIR: data,
            STIVA_S3_PORT: s3Port,
            STIVA_CONSOLE_PORT: consolePort,
            STIVA_ACCESS_KEY: accessKey,
            STIVA_SECRET_KEY: secret,
        },
        stdio: 'ignore',
    });
    const origin = `http://127.0.0.1:${consolePort}`;
    try {
        await expect
            .poll(async () => (await request.get(`${origin}/_health`).catch(() => null))?.ok())
            .toBe(true);
        await page.goto(origin);
        await page.locator('#access-key').fill(accessKey);
        await page.locator('#secret-key').fill(secret);
        await page.locator('#login-btn').click();
        await page.locator('#create-bucket-btn').click();
        await page.locator('#new-bucket-name').fill('browser-live');
        await page.locator('#confirm-create-bucket').click();
        await page.locator('.bucket-card').filter({ hasText: 'browser-live' }).click();
        const payload = Buffer.from('live console test\n');
        await page.locator('#file-input').setInputFiles({
            name: 'live.txt',
            mimeType: 'text/plain',
            buffer: payload,
        });
        await expect(page.getByRole('button', { name: 'live.txt', exact: true })).toBeVisible();
        const incoming = page.waitForEvent('download');
        await page.getByRole('button', { name: 'Download live.txt' }).click();
        const download = await incoming;
        expect(download.suggestedFilename()).toBe('live.txt');
        expect(await readFile(await download.path())).toEqual(payload);
    } finally {
        if (server.pid && server.exitCode === null && server.signalCode === null) {
            const exited = once(server, 'exit');
            server.kill();
            await exited;
        }
        await rm(data, { recursive: true, force: true });
    }
});
