import { chromium } from "playwright-core";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";

const base = (process.env.ORBIT_WEB_URL || "http://127.0.0.1:5173").replace(/\/+$/, "");
const suffix = Date.now().toString(36);
const email = "audit-" + suffix + "@example.com";
const password = "orbit-browser-test-123";
const projectName = "Audit Project " + suffix;
const repoName = "acme/browser-audit-" + suffix;
const appName = "audit-app";
const shots = process.env.ORBIT_UI_SHOTS || path.join(os.tmpdir(), "orbit-ui-audit");
fs.mkdirSync(shots, { recursive: true });
const resultsPath = process.env.ORBIT_UI_RESULTS || path.join(shots, "results.txt");
const results = [];
const consoleErrors = [];
const pageErrors = [];
function pass(msg) { results.push("PASS " + msg); console.log("PASS " + msg); }
function fail(msg) { results.push("FAIL " + msg); console.log("FAIL " + msg); throw new Error(msg); }
function assert(cond, msg) { if (!cond) fail(msg); pass(msg); }

const browserCandidates = [
  process.env.ORBIT_BROWSER_PATH,
  "C:\\Program Files (x86)\\Microsoft\\Edge\\Application\\msedge.exe",
  "C:\\Program Files\\Microsoft\\Edge\\Application\\msedge.exe",
  "C:\\Program Files\\Google\\Chrome\\Application\\chrome.exe",
  "/usr/bin/google-chrome",
  "/usr/bin/chromium",
  "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome",
].filter(Boolean);
const executablePath = browserCandidates.find((p) => fs.existsSync(p));
if (!executablePath) throw new Error("No Chromium browser found. Set ORBIT_BROWSER_PATH.");
const browser = await chromium.launch({ executablePath, headless: true, args: ["--no-sandbox"] });
const context = await browser.newContext({ viewport: { width: 1440, height: 900 } });
const page = await context.newPage();
page.on("console", (m) => { if (m.type() === "error") consoleErrors.push(m.text()); });
page.on("pageerror", (e) => pageErrors.push(String(e)));

async function noOverflow(label) {
  const ok = await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth + 1);
  assert(ok, "no horizontal overflow: " + label);
}
async function smallTargets(label) {
  const small = await page.evaluate(() => {
    const sel = 'button:not([disabled]), a[href], select:not([disabled]), input:not([disabled]), textarea:not([disabled]), [role="button"]:not([aria-disabled="true"])';
    const out = [];
    for (const el of document.querySelectorAll(sel)) {
      const r = el.getBoundingClientRect();
      const s = getComputedStyle(el);
      if (r.width === 0 || r.height === 0 || s.visibility === "hidden" || s.display === "none") continue;
      if (r.width < 44 || r.height < 44) {
        out.push({ tag: el.tagName, text: (el.getAttribute("aria-label") || el.textContent || "").trim().slice(0, 40), w: Math.round(r.width), h: Math.round(r.height) });
      }
    }
    return out;
  });
  assert(small.length === 0, "tap targets >= 44px: " + label + (small.length ? " -> " + JSON.stringify(small) : ""));
}

await page.goto(base + "/", { waitUntil: "domcontentloaded" });
await page.getByRole("heading", { level: 1, name: "Sign in to Orbit" }).waitFor({ timeout: 15000 });
assert((await page.locator("h1").count()) === 1, "login: exactly one h1");
assert((await page.locator("header").count()) === 1 && (await page.locator("nav").count()) >= 1 && (await page.locator("main").count()) === 1 && (await page.locator("footer").count()) === 1, "login: header/nav/main/footer landmarks present");
await page.screenshot({ path: shots + "/01-login.png" });

// Register through the UI
await page.getByRole("link", { name: "Create an account" }).click();
await page.waitForURL("**/register");
await page.getByRole("heading", { level: 1, name: "Create your Orbit account" }).waitFor();
assert((await page.locator("header").count()) === 1 && (await page.locator("nav").count()) >= 1 && (await page.locator("main").count()) === 1 && (await page.locator("footer").count()) === 1, "register: landmarks present");
await page.getByLabel("Display name").fill("Audit Tester");
await page.getByLabel("Email").fill(email);
await page.getByLabel("Password").fill(password);
await page.getByRole("button", { name: "Create account" }).click();
await page.waitForURL(base + "/", { timeout: 20000 });
await page.getByRole("heading", { level: 1, name: "Projects" }).waitFor({ timeout: 15000 });
pass("register creates account and lands on projects");

// Projects page: create dialog, escape/focus behavior
const newProjectBtn = page.getByRole("button", { name: "New project" }).first();
await newProjectBtn.click();
let dialog = page.getByRole("dialog");
await dialog.waitFor();
assert(await page.evaluate(() => document.activeElement?.closest('[role="dialog"]') !== null), "new-project dialog receives focus");
for (let i = 0; i < 8; i++) await page.keyboard.press("Tab");
assert(await page.evaluate(() => document.activeElement?.closest('[role="dialog"]') !== null), "Tab stays inside dialog (focus trap)");
for (let i = 0; i < 3; i++) await page.keyboard.press("Shift+Tab");
assert(await page.evaluate(() => document.activeElement?.closest('[role="dialog"]') !== null), "Shift+Tab stays inside dialog (focus trap)");
await page.keyboard.press("Escape");
await dialog.waitFor({ state: "hidden" });
assert(await page.evaluate(() => (document.activeElement?.textContent || "").includes("New project")), "escape closes dialog and restores focus");
await newProjectBtn.click();
dialog = page.getByRole("dialog");
await dialog.waitFor();
await dialog.getByLabel("Project name").fill(projectName);
await dialog.getByLabel("Description").fill("Created by the antifraud UI audit.");
await dialog.getByRole("button", { name: "Create project" }).click();
await page.waitForURL("**/projects/*", { timeout: 15000 });
const projectUrl = page.url();
const projectId = projectUrl.split("/projects/")[1].split("?")[0];
await page.getByRole("heading", { level: 1, name: projectName }).waitFor({ timeout: 15000 });
pass("project created through dialog: " + projectId);

// Connect repository dialog
await page.getByRole("button", { name: "Connect repository" }).first().click();
dialog = page.getByRole("dialog");
await dialog.waitFor();
await page.keyboard.press("Escape");
await dialog.waitFor({ state: "hidden" });
pass("repository dialog closes with Escape");
await page.getByRole("button", { name: "Connect repository" }).first().click();
dialog = page.getByRole("dialog");
await dialog.getByLabel("Repository (owner/name)").fill(repoName);
await dialog.getByRole("button", { name: "Connect", exact: true }).click();
await dialog.waitFor({ state: "hidden", timeout: 15000 });
await page.getByText(repoName, { exact: false }).first().waitFor({ timeout: 10000 });
pass("repository connected through dialog");

// Add environment with validation error state
await page.getByRole("button", { name: "Add environment" }).click();
dialog = page.getByRole("dialog");
await dialog.waitFor();
await dialog.getByRole("button", { name: "Add environment" }).click();
await dialog.getByText("Name is required").waitFor({ timeout: 5000 });
pass("environment dialog shows validation error");
await dialog.getByLabel("Environment name").fill("QA");
await dialog.getByRole("button", { name: "Add environment" }).click();
await dialog.waitFor({ state: "hidden", timeout: 15000 });
await page.getByText("QA", { exact: true }).waitFor({ timeout: 10000 });
pass("environment created through dialog");

// Create application
await page.getByRole("button", { name: "New application" }).first().click();
dialog = page.getByRole("dialog");
await dialog.waitFor();
await dialog.getByLabel("Name").fill(appName);
await dialog.getByLabel("Repository").selectOption({ label: repoName });
await dialog.getByRole("button", { name: "Create application" }).click();
await dialog.waitFor({ state: "hidden", timeout: 15000 });
const appCard = page.getByRole("link").filter({ hasText: appName }).first();
await appCard.waitFor({ timeout: 10000 });
await appCard.click();
await page.waitForURL("**/applications/*", { timeout: 15000 });
const appUrl = page.url();
const appId = appUrl.split("/applications/")[1].split("?")[0];
await page.getByRole("heading", { level: 1, name: appName }).waitFor({ timeout: 15000 });
pass("application created and opened: " + appId);
await page.getByRole("heading", { name: "Runtime status" }).waitFor({ timeout: 10000 });
await page.getByText("No running deployment").waitFor({ timeout: 10000 });
await page.screenshot({ path: shots + "/02-application.png", fullPage: true });

// Deploy
await page.getByRole("button", { name: "Deploy" }).first().click();
dialog = page.getByRole("dialog");
await dialog.waitFor();
assert(await page.evaluate(() => document.activeElement?.closest('[role="dialog"]') !== null), "deploy dialog receives focus");
await dialog.getByLabel("Branch").fill("main");
await dialog.getByRole("button", { name: "Queue deployment" }).click();
await page.getByRole("dialog").filter({ hasText: "Lifecycle events" }).waitFor({ timeout: 15000 });
pass("deployment auto-opens the live logs and events dialog");
await page.waitForTimeout(1000);
await page.keyboard.press("Escape");
await page.getByRole("dialog").waitFor({ state: "hidden" });
const logBtn = page.getByRole("button", { name: "Logs" }).first();
await logBtn.waitFor({ timeout: 20000 });
await page.waitForTimeout(2500);
await page.screenshot({ path: shots + "/03-deployment.png", fullPage: true });
pass("deployment queued and row renders");

// Live deployment logs/events dialog and Escape/focus restore
await logBtn.click();
dialog = page.getByRole("dialog");
await dialog.waitFor();
await dialog.getByText("Lifecycle events").waitFor({ timeout: 5000 });
await page.waitForTimeout(1500);
const logDialogText = await dialog.innerText();
assert(logDialogText.length > 30, "deployment log dialog renders content");
await page.keyboard.press("Escape");
await dialog.waitFor({ state: "hidden" });
assert(await page.evaluate(() => (document.activeElement?.textContent || "").includes("Logs")), "deployment log dialog restores focus to Logs button");
pass("deployment SSE dialog opens, shows content, closes on Escape and restores focus");

// Refresh
await page.getByRole("button", { name: "Refresh" }).click();
pass("deployments refresh control clickable");

// Environment variables flow
await page.getByRole("link", { name: "Back to " + projectName }).click();
await page.waitForURL("**/projects/" + projectId);
await page.getByRole("heading", { level: 1, name: projectName }).waitFor();
await page.getByRole("link", { name: "Variables" }).first().click();
await page.waitForURL("**/environments/*");
const envHeading = await page.getByRole("heading", { level: 1 }).innerText();
assert(envHeading !== "Environment configuration" && envHeading.endsWith("environment configuration"), "environment page keeps environment name from navigation: " + envHeading);
const backLinkText = await page.getByRole("link", { name: "Back to project" }).innerText();
assert(backLinkText.includes("Back to project"), "environment page back link points to project");
await page.getByLabel("Key").fill("APP_MESSAGE");
await page.getByLabel("Value").fill("hello from the UI audit");
await page.getByRole("button", { name: "Save variable" }).click();
await page.getByText("APP_MESSAGE", { exact: true }).waitFor({ timeout: 10000 });
pass("variable created through dialog");
await page.getByLabel("Key").fill("SESSION_KEY");
await page.getByLabel("Value").fill("browser-secret-value-123");
await page.getByLabel("Type").selectOption("secret");
await page.getByRole("button", { name: "Store secret" }).click();
await page.getByText("SESSION_KEY", { exact: true }).waitFor({ timeout: 10000 });
const html = await page.content();
assert(!html.includes("browser-secret-value-123"), "secret value is not rendered after saving");
pass("secret stored, value not displayed");
const varRow = page.locator("div.flex.flex-wrap.items-center.justify-between").filter({ hasText: "APP_MESSAGE" });
page.once("dialog", (d) => d.accept());
await varRow.getByRole("button", { name: "Remove" }).click();
await page.getByText("Removed").waitFor({ timeout: 10000 });
await varRow.waitFor({ state: "detached", timeout: 10000 });
pass("variable removed with confirmation");
await page.getByRole("link", { name: "Back to project" }).click();
await page.waitForURL("**/projects/" + projectId);
await page.getByRole("heading", { level: 1, name: projectName }).waitFor();
pass("back link returns to project");

// Sign out and sign back in
await page.getByRole("button", { name: "Sign out" }).first().click();
await page.waitForURL("**/login", { timeout: 15000 });
await page.getByRole("heading", { level: 1, name: "Sign in to Orbit" }).waitFor();
await page.getByLabel("Email").fill(email);
await page.getByLabel("Password").fill("wrong-password");
await page.getByRole("button", { name: "Sign in" }).click();
const loginAlert = page.getByRole("alert").first();
await loginAlert.waitFor({ timeout: 15000 });
const loginAlertText = await loginAlert.innerText();
assert(loginAlertText.length > 0, "login shows an error state for wrong credentials: " + loginAlertText.slice(0, 80));
await page.getByLabel("Password").fill(password);
await page.getByRole("button", { name: "Sign in" }).click();
await page.waitForURL(base + "/", { timeout: 15000 });
await page.getByRole("heading", { level: 1, name: "Projects" }).waitFor({ timeout: 15000 });
pass("sign out and sign in again works");

// Mobile responsiveness and navigation
await page.setViewportSize({ width: 375, height: 812 });
await page.goto(base + "/", { waitUntil: "domcontentloaded" });
await page.getByRole("heading", { level: 1, name: "Projects" }).waitFor({ timeout: 15000 });
await noOverflow("mobile projects");
await smallTargets("mobile projects");
const navBtn = page.getByRole("button", { name: "Open navigation" });
await navBtn.waitFor({ timeout: 5000 });
assert((await navBtn.getAttribute("aria-expanded")) === "false", "mobile nav toggle starts collapsed");
await navBtn.click();
const closeBtn = page.getByRole("button", { name: "Close navigation" });
await closeBtn.waitFor();
assert((await closeBtn.getAttribute("aria-expanded")) === "true", "mobile nav toggle reports expanded");
await page.getByRole("navigation", { name: "Mobile navigation" }).waitFor();
pass("mobile navigation opens and exposes landmark");
await page.screenshot({ path: shots + "/04-mobile-projects.png", fullPage: true });
await closeBtn.click();

await page.goto(base + "/projects/" + projectId, { waitUntil: "domcontentloaded" });
await page.getByRole("heading", { level: 1, name: projectName }).waitFor({ timeout: 15000 });
await noOverflow("mobile project");
await smallTargets("mobile project");
await page.screenshot({ path: shots + "/05-mobile-project.png", fullPage: true });

await page.goto(base + "/projects/" + projectId + "/applications/" + appId, { waitUntil: "domcontentloaded" });
await page.getByRole("heading", { level: 1, name: appName }).waitFor({ timeout: 15000 });
await page.getByRole("heading", { name: "Runtime status" }).waitFor({ timeout: 15000 });
await noOverflow("mobile application");
await smallTargets("mobile application");
await page.screenshot({ path: shots + "/06-mobile-application.png", fullPage: true });

await page.getByRole("button", { name: "Deploy" }).first().click();
dialog = page.getByRole("dialog");
await dialog.waitFor();
const box = await dialog.boundingBox();
assert(box && box.x >= 0 && box.x + box.width <= 375, "mobile dialog fits viewport");
await page.keyboard.press("Escape");
await dialog.waitFor({ state: "hidden" });
pass("mobile dialog closes on Escape");

// Mobile login screen after clearing the session
await context.clearCookies();
await page.goto(base + "/login", { waitUntil: "domcontentloaded" });
await page.getByRole("heading", { level: 1, name: "Sign in to Orbit" }).waitFor({ timeout: 15000 });
await noOverflow("mobile login");
await smallTargets("mobile login");
await page.screenshot({ path: shots + "/07-mobile-login.png", fullPage: true });

results.push("CONSOLE_ERRORS=" + JSON.stringify(consoleErrors));
results.push("PAGE_ERRORS=" + JSON.stringify(pageErrors));
console.log("CONSOLE_ERRORS=" + JSON.stringify(consoleErrors));
console.log("PAGE_ERRORS=" + JSON.stringify(pageErrors));
if (pageErrors.length) fail("uncaught page errors present");
await browser.close();
fs.writeFileSync(resultsPath, results.join("\n") + "\n");
console.log("SHOTS=" + shots);
console.log("UI_AUDIT_OK");
