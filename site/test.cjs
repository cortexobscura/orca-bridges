"use strict";
// tests dist/site in a real browser, below the path that github pages uses. run
// it with `make site-test`, and CHROMIUM with the path of chrome or chromium.
// with SHOTS=<folder> it also saves pictures of the page.
const assert = require("node:assert/strict");
const fs = require("node:fs");
const http = require("node:http");
const path = require("node:path");
const { chromium } = require("playwright-core");
const axe = require("axe-core");

const root = path.join(__dirname, "..");
const site = path.join(root, "dist/site");
const prefix = "/orca-bridges/";
const steps = ["message", "seen", "queue", "bot", "answer", "filter", "delivered"];
const types = { ".html": "text/html; charset=utf-8", ".css": "text/css", ".js": "text/javascript", ".svg": "image/svg+xml" };
// the text that core/secret puts in the place of a secret, and the line of the log.
const removed = /const Removed = "(.+)"/.exec(read("core/secret/secret.go"))[1];
const logLine = "a secret was removed from an answer";

function read(file) {
  return fs.readFileSync(path.join(root, file), "utf8");
}

const lines = (text) => text.split("\n").map((line) => line.trim()).filter(Boolean);

// serves the public files only, and only below the prefix.
const server = http.createServer((request, response) => {
  const { pathname } = new URL(request.url, "http://localhost");
  const name = pathname === prefix ? "index.html" : pathname.slice(prefix.length);
  if (!pathname.startsWith(prefix) || !fs.readdirSync(site).includes(name)) {
    response.writeHead(404).end();
    return;
  }
  response.writeHead(200, { "content-type": types[path.extname(name)] });
  response.end(fs.readFileSync(path.join(site, name)));
});

let browser, base;

// opens the page, runs the check, and fails on each error and outside request.
async function check(name, options, run) {
  const context = await browser.newContext({ viewport: { width: 1440, height: 900 }, ...options });
  const page = await context.newPage();
  page.setDefaultTimeout(15000);
  const errors = [];
  page.on("pageerror", (error) => errors.push(error.message));
  page.on("console", (message) => message.type() === "error" && errors.push(message.text()));
  page.on("response", (response) => response.status() >= 400 && errors.push(response.status() + " " + response.url()));
  page.on("request", (request) => request.url().startsWith(base) || errors.push("outside request: " + request.url()));
  await page.goto(base);
  await run(page);
  assert.deepEqual(errors, [], name);
  assert.deepEqual(await context.cookies(), [], name + ": cookies");
  await context.close();
  console.log("passed:", name);
}

const demo = (page) => page.evaluate(() => {
  const { state, step } = document.getElementById("demo").dataset;
  const seen = [...document.querySelectorAll("#demo li[data-step]")].filter((li) => li.checkVisibility({ visibilityProperty: true }));
  return { case: document.getElementById("demo").dataset.case, state, step, shown: seen.map((li) => li.dataset.step) };
});
const ready = (page) => page.waitForSelector('#demo[data-ready="true"]');
const done = (page) => page.waitForSelector('#demo[data-state="done"]');
const pick = (page, name) => page.click(`#demo [data-play="${name}"]`);
const chat = (page, name) => page.innerText(`#demo [data-case="${name}"] [data-step="delivered"]`);

async function fits(page, name) {
  const wide = await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth);
  assert.equal(wide, 0, name + ": the page is wider than the window");
}

async function accessible(page, name) {
  await page.evaluate(axe.source);
  const { violations } = await page.evaluate(() => window.axe.run(document, {
    runOnly: ["wcag2a", "wcag2aa", "wcag21a", "wcag21aa", "wcag22aa", "best-practice"],
  }));
  assert.deepEqual(violations.map((v) => [v.id, v.nodes.map((n) => n.failureSummary + " " + n.html)]), [], name);
}

// axe cannot measure text over a gradient or a drawing. this takes a picture with
// no text, and compares each text with the worst pixel behind it.
async function contrast(page, name) {
  const texts = await page.evaluate(() => {
    const all = [];
    const walk = document.createTreeWalker(document.body, NodeFilter.SHOW_TEXT);
    while (walk.nextNode()) {
      const el = walk.currentNode.parentElement;
      if (!walk.currentNode.data.trim() || !el.checkVisibility({ visibilityProperty: true }) || el.closest(".skip, .eyes, svg")) continue;
      const { color, fontSize, fontWeight } = getComputedStyle(el);
      const size = parseFloat(fontSize);
      const range = document.createRange();
      range.selectNodeContents(walk.currentNode);
      for (const box of range.getClientRects()) {
        if (box.width < 3 || box.height < 3) continue;
        all.push({
          text: walk.currentNode.data.trim(),
          color: color.match(/[\d.]+/g).slice(0, 3).map(Number),
          need: size >= 24 || (size >= 18.66 && fontWeight >= 700) ? 3 : 4.5,
          // without the edges, where the box of the next line can begin.
          box: [box.x + scrollX, box.y + scrollY + box.height / 5, box.width, (box.height * 3) / 5].map(Math.round),
        });
      }
    }
    const sheet = new CSSStyleSheet();
    sheet.replaceSync("* { color: transparent !important; text-decoration-color: transparent !important; transition: none !important }");
    document.adoptedStyleSheets = [sheet];
    return all;
  });
  const picture = (await page.screenshot({ fullPage: true })).toString("base64");
  await page.evaluate(() => { document.adoptedStyleSheets = []; });
  const blank = await browser.newPage();
  const low = await blank.evaluate(async ({ picture, texts }) => {
    const image = new Image();
    image.src = "data:image/png;base64," + picture;
    await image.decode();
    const canvas = new OffscreenCanvas(image.width, image.height).getContext("2d", { willReadFrequently: true });
    canvas.drawImage(image, 0, 0);
    const light = (rgb) => {
      const [r, g, b] = rgb.map((v) => (v / 255 <= 0.04045 ? v / 255 / 12.92 : ((v / 255 + 0.055) / 1.055) ** 2.4));
      return 0.2126 * r + 0.7152 * g + 0.0722 * b;
    };
    return texts.flatMap(({ text, color, need, box }) => {
      const { data } = canvas.getImageData(...box);
      const own = light(color);
      let worst = 21;
      for (let i = 0; i < data.length; i += 4) {
        const behind = light([data[i], data[i + 1], data[i + 2]]);
        worst = Math.min(worst, (Math.max(own, behind) + 0.05) / (Math.min(own, behind) + 0.05));
      }
      return worst < need ? [`${worst.toFixed(2)}: ${text}`] : [];
    });
  }, { picture, texts });
  await blank.close();
  assert(texts.length > 50);
  assert.deepEqual(low, [], name + ": contrast");
}

async function shot(page, name, fullPage = false) {
  if (!process.env.SHOTS) return;
  if (name.startsWith("demo")) {
    await page.locator("#demo-next").evaluate((el) => el.scrollIntoView({ behavior: "instant" }));
    await page.waitForTimeout(700); // the mark on its way to the next place
  }
  await page.screenshot({ path: path.join(process.env.SHOTS, name + ".png"), fullPage });
}

async function tests() {
  await check("words, links and commands", {}, async (page) => {
    await ready(page);
    assert.deepEqual(
      await page.$$eval("section[id], header[id]", (all) => all.map((el) => el.id)),
      ["top", "demo", "networks", "how", "start"],
    );
    const links = await page.$$eval("a[href]", (all) => all.map((a) => a.getAttribute("href")));
    for (const link of links) {
      if (link.startsWith("#")) assert(await page.$(link), "no target for " + link);
      else assert.match(link, /^https:\/\//, "a link must be relative to the page, or whole");
    }
    // the browser of the test does not ask for the icon, so look at the names too.
    const files = await page.$$eval("link[href], [src]", (all) => all.map((el) => el.getAttribute("href") ?? el.getAttribute("src")));
    for (const file of files) assert(fs.readdirSync(site).includes(file), "not a file next to the page: " + file);
    // each command of the page is a line of the guide of its bridge, in the same
    // order, so it cannot get old alone.
    for (const [i, name] of ["kallisti", "deltachat"].entries()) {
      const guide = lines(read(name + "/README.md"));
      const commands = lines((await page.locator(".guides > div").nth(i).locator("pre").allTextContents()).join("\n"));
      assert(commands.length > 5);
      let at = -1;
      for (const command of commands) {
        at = guide.indexOf(command, at + 1);
        assert(at >= 0, `not in the guide of ${name}, or not in this order: ${command}`);
      }
    }
    // the short way comes first, and what the page says of it is what the code does.
    const kallisti = page.locator(".guides > div").first();
    assert.equal(await kallisti.locator("ol > li").nth(2).locator("pre").textContent(), "bin/kali setup");
    const minutes = /codeTime = (\d+) \* time\.Minute/.exec(read("kallisti/internal/setup/owner.go"))[1];
    assert((await kallisti.innerText()).includes(`ends after ${minutes} minutes`));
    // the link to the way by hand needs its heading in the guide.
    assert(links.some((link) => link.endsWith("/kallisti#setup-by-hand")));
    assert(lines(read("kallisti/README.md")).includes("### setup by hand"));
    // the content security policy of the page allows no inline code.
    assert.equal(await page.locator("[style], style, script:not([src])").count(), 0);
  });

  await check("the demo starts by itself, and can be paused", {}, async (page) => {
    // the test moves the clock of the page, so a slow machine changes nothing.
    await page.clock.install();
    await page.reload();
    await ready(page);
    // what starts by itself ends by itself.
    const long = await page.evaluate(() => document.getAnimations().filter((a) => a.effect.getComputedTiming().endTime > 5000).length);
    assert.equal(long, 0, "an animation of more than 5 seconds");
    await page.clock.pauseAt(Date.now() + 60000);
    const pace = 1150;
    const button = page.locator("#demo-replay");
    const live = () => page.getAttribute('#demo [role="status"]', "aria-live");
    await page.locator("#demo-title").evaluate((el) => el.scrollIntoView({ behavior: "instant" }));
    await page.waitForSelector('#demo[data-step="message"]');
    await page.clock.runFor(2 * pace);
    assert.deepEqual((await demo(page)).shown, steps.slice(0, 3));
    assert.equal(await live(), "off", "nobody asked for this run, so a screen reader must not say it");
    assert.equal(await button.innerText(), "Pause");
    await button.click();
    const paused = await demo(page);
    assert.equal(paused.state, "idle");
    await page.clock.runFor(20000);
    assert.deepEqual(await demo(page), paused, "the demo must stay paused");
    assert.equal(await page.textContent('#demo [role="status"]'), await page.getAttribute('#demo [data-case="answer"] [data-step="queue"]', "data-say"));
    assert.equal(await button.innerText(), "Play");
    await button.click();
    assert.equal(await live(), "polite");
    await page.clock.runFor(pace);
    assert.deepEqual((await demo(page)).shown, steps.slice(0, 5));
    await shot(page, "demo-answer");
    await page.clock.runFor(2 * pace);
    assert.deepEqual((await demo(page)).shown, steps);
    assert.equal(await button.innerText(), "Play again");
    assert.match(await chat(page, "answer"), /finished at 02:14/);
  });

  await check("the filter takes the secret out and the rest arrives", {}, async (page) => {
    await ready(page);
    await pick(page, "secret");
    await done(page);
    const text = await chat(page, "secret");
    assert(text.includes(`Its GitHub token is ${removed} and you may want to move it.`), text);
    assert(!text.includes("ghp_"));
    const filter = await page.innerText('#demo [data-case="secret"] [data-step="filter"]');
    assert(filter.includes(removed) && filter.includes(logLine), filter);
    assert(read("deltachat/internal/bridge/bot.go").includes(`"${logLine}"`));
    await shot(page, "demo-secret");
  });

  await check("the demo works with the keyboard", { reducedMotion: "reduce" }, async (page) => {
    await ready(page);
    await page.keyboard.press("Tab");
    assert.equal(await page.evaluate(() => document.activeElement.getAttribute("href")), "#main");
    await page.focus('#demo [data-play="answer"]');
    await page.keyboard.press("Tab");
    await page.keyboard.press("Enter");
    assert.equal((await demo(page)).case, "secret");
    await page.keyboard.press("Tab");
    await page.keyboard.press("Tab");
    assert.equal(await page.evaluate(() => document.activeElement.id), "demo-next");
    const outline = await page.evaluate(() => getComputedStyle(document.activeElement).outlineStyle);
    assert.notEqual(outline, "none", "the focus must be visible");
    for (const [i, step] of steps.entries()) {
      await page.keyboard.press("Space");
      assert.deepEqual((await demo(page)).shown, steps.slice(0, i + 1));
      const say = await page.getAttribute(`#demo [data-case="secret"] [data-step="${step}"]`, "data-say");
      assert.equal(await page.textContent('#demo [role="status"]'), say);
    }
  });

  await check("reduced motion shows the end at once", { reducedMotion: "reduce" }, async (page) => {
    await ready(page);
    for (const name of ["answer", "secret"]) {
      await pick(page, name);
      const now = await demo(page);
      assert.equal(now.state, "done");
      assert.deepEqual(now.shown, steps);
    }
    const moving = await page.evaluate(() => document.getAnimations().filter((a) => a.playState === "running").length);
    assert.equal(moving, 0, "an animation runs");
  });

  await check("without javascript all text is there", { javaScriptEnabled: false, viewport: { width: 390, height: 844 } }, async (page) => {
    assert.equal(await page.locator("#demo li[data-step]:visible").count(), 2 * steps.length);
    assert.equal(await page.locator("button:visible").count(), 0);
    assert((await chat(page, "secret")).includes(removed));
    await fits(page, "no javascript");
  });

  for (const [width, height] of [[320, 568], [390, 844], [768, 1024], [900, 700], [1024, 768], [1280, 720], [1440, 700], [1440, 900], [1920, 1080]]) {
    await check(`${width} x ${height}: it fits, axe finds nothing, and the contrast is enough`, { viewport: { width, height }, reducedMotion: "reduce" }, async (page) => {
      await ready(page);
      await fits(page, width);
      await shot(page, `top-${width}x${height}`);
      await accessible(page, width + " answer");
      await contrast(page, String(width));
      await pick(page, "secret");
      await fits(page, width + " secret");
      await accessible(page, width + " secret");
      await contrast(page, String(width));
      await shot(page, `full-${width}x${height}`, true);
    });
  }
}

server.listen(0, "127.0.0.1", async () => {
  try {
    assert(process.env.CHROMIUM, "set CHROMIUM to the path of chrome or chromium");
    base = `http://127.0.0.1:${server.address().port}${prefix}`;
    browser = await chromium.launch({ executablePath: process.env.CHROMIUM });
    await tests();
  } catch (error) {
    console.error(error);
    process.exitCode = 1;
  } finally {
    await browser?.close();
    server.close();
  }
});
