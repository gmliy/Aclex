// Captures clean UI screenshots of a freshly booted Aclex stack for
// docs/screenshots/. Designed to run on a throwaway CI runner against a
// brand-new empty database with dummy credentials, so every capture shows
// zero-data UI: no real keys, domains, or personal data.
//
// Usage:   node capture-screenshots.mjs <output-dir>
// Env:     ADMIN_USERNAME, ADMIN_PASSWORD, BASE_URL (optional)
//
// The app locale defaults to zh on a fresh profile (no localStorage), so
// captures render the Chinese UI. SSE task streams stay open, so pages use
// "load" (never "networkidle") plus a short settle delay.

import { chromium } from "playwright";
import { mkdirSync } from "node:fs";
import path from "node:path";

const OUT = process.argv[2] || "docs/screenshots";
const BASE = process.env.BASE_URL || "http://127.0.0.1:3000";
const USER = process.env.ADMIN_USERNAME || "admin";
const PASS = process.env.ADMIN_PASSWORD || "";

const PC_VIEWPORT = { width: 1440, height: 900 };
const MOBILE_VIEWPORT = { width: 390, height: 844 };

// Authenticated pages captured after a single login per context.
const PAGES = [
  { path: "/", file: "dashboard" },
  { path: "/live/monitor", file: "live-monitor" },
  { path: "/media", file: "media" },
];

mkdirSync(path.join(OUT, "pc"), { recursive: true });
mkdirSync(path.join(OUT, "mobile"), { recursive: true });

async function shoot(page, file, dir) {
  await page.waitForLoadState("load");
  await page.waitForTimeout(2000); // let React hydrate + SSE/avatar fetches settle
  await page.screenshot({ path: path.join(OUT, dir, `${file}.png`) });
  console.log(`captured ${dir}/${file}.png`);
}

async function login(page) {
  await page.goto(`${BASE}/login`, { waitUntil: "load" });
  await page.waitForTimeout(1000);
  await page.fill("#email", USER);
  await page.fill("#password", PASS);
  await Promise.all([
    page.waitForURL((u) => !u.pathname.startsWith("/login"), { timeout: 20000 }),
    page.click('button[type="submit"]'),
  ]);
  await page.waitForLoadState("load");
  await page.waitForTimeout(1500);
}

const browser = await chromium.launch();
try {
  // ---- Desktop (PC) context ----
  const pcCtx = await browser.newContext({
    viewport: PC_VIEWPORT,
    deviceScaleFactor: 2,
  });
  const pcPage = await pcCtx.newPage();
  await pcPage.goto(`${BASE}/login`, { waitUntil: "load" });
  await pcPage.waitForTimeout(1500);
  await shoot(pcPage, "login", "pc"); // unauthenticated capture
  await login(pcPage); // token persists in this context
  for (const p of PAGES) {
    await pcPage.goto(`${BASE}${p.path}`, { waitUntil: "load" });
    await shoot(pcPage, p.file, "pc");
  }
  await pcCtx.close();

  // ---- Mobile context ----
  const mCtx = await browser.newContext({
    viewport: MOBILE_VIEWPORT,
    deviceScaleFactor: 2,
    isMobile: true,
    hasTouch: true,
  });
  const mPage = await mCtx.newPage();
  await mPage.goto(`${BASE}/login`, { waitUntil: "load" });
  await mPage.waitForTimeout(1500);
  await shoot(mPage, "login", "mobile");
  await login(mPage);
  for (const p of PAGES) {
    await mPage.goto(`${BASE}${p.path}`, { waitUntil: "load" });
    await shoot(mPage, p.file, "mobile");
  }
  await mCtx.close();
} finally {
  await browser.close();
}

console.log("screenshots written to", OUT);
