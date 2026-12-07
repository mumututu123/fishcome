const { spawn } = require('node:child_process');
const { once } = require('node:events');
const { chromium } = require('playwright');
const { availablePort, launcherPath, printVersion, waitForHealth } = require('./release-fixtures.cjs');

async function setup(t) {
  const { version } = printVersion(launcherPath);
  async function launch(port) {
    port ??= await availablePort();
    const child = spawn(launcherPath, ['--headless', '--loopback', '--port', String(port)], { windowsHide: true, stdio: 'ignore' });
    async function stop() {
      if (child.exitCode !== null || child.signalCode !== null) return;
      const stopped = once(child, 'exit');
      child.kill();
      await stopped;
    }
    t.after(stop);
    await waitForHealth(port, version);
    return { url: 'http://127.0.0.1:' + port, port, stop };
  }

  const browser = await chromium.launch();
  t.after(() => browser.close());
  const errors = [];
  async function ready(page) {
    await page.waitForFunction(() => window.tide).catch(async error => {
      const message = await page.locator('#networkStatus').textContent();
      throw new Error(`世界未就绪：${message}；页面异常：${errors.join('、')}`, { cause: error });
    });
  }
  async function open(url, nick) {
    const context = await browser.newContext();
    const page = await context.newPage();
    page.on('pageerror', error => errors.push(error.message));
    await page.goto(url);
    await page.locator('#nickInput').fill(nick);
    await page.locator('#welcomeForm .primary').click();
    await ready(page);
    return page;
  }

  return { launch, open, ready, errors };
}

async function prepareInvite(page, url) {
  await page.locator('#connect').click();
  await page.locator('#peerUrl').fill(url);
}

async function invite(page, url) {
  await prepareInvite(page, url);
  await page.locator('#connectionForm .primary').click();
}

async function chat(from, to, message) {
  await from.locator('#chatInput').fill(message);
  await from.locator('#chatForm button').click();
  await to.locator('#chatMessages .message').filter({ hasText: message }).waitFor();
}

module.exports = { setup, prepareInvite, invite, chat };
