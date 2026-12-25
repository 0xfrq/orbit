# Browser UI verification (2026-12-25)

This record covers the browser click-through performed after the anti-slop audit. It is separate from the HTTP and worker smoke test recorded in `docs/SMOKE_TEST.md`.

## Environment

- Orbit API on `127.0.0.1:8080` with the local PostgreSQL 16.16 (port 55433), Redis 8.12.2 (port 56379) and NATS JetStream 2.15.4 (port 54222) instances.
- Console served by Vite dev server on `127.0.0.1:5174`, proxying `/api` to `http://localhost:8080`. Port 5173 was already serving an unrelated local application, so the next free port was used.
- `orbit-worker` connected to the same NATS instance with a dummy agent address (`127.0.0.1:59443`). No Kubernetes agent, Docker daemon, registry or cluster was available.
- Browser: Microsoft Edge in headless mode driven by `playwright-core`, which is a devDependency of `web/`. The committed script is `web/e2e/ui-audit.mjs`.
- Screenshots from the recorded run are local, gitignored artifacts under `D:\orbit\.tmp\uitest\shots` (`01-login.png` through `07-mobile-login.png`).

## Command

```powershell
. D:\orbit\scripts\env.ps1
$env:ORBIT_WEB_URL = 'http://127.0.0.1:5174'
$env:ORBIT_UI_SHOTS = 'D:\orbit\.tmp\uitest\shots'
Set-Location D:\orbit\web
npm run ui:audit
```

Optional environment variables: `ORBIT_BROWSER_PATH` (explicit Chromium browser executable) and `ORBIT_UI_RESULTS` (results file path). By default the script looks for Edge or Chrome in standard locations and writes screenshots plus `results.txt` to `orbit-ui-audit` under the OS temporary directory.

Recorded result: **43 checks passed, `UI_AUDIT_OK`, 0 page errors**. There were 3 browser console messages for HTTP 401 responses, all expected: refresh probes without a session cookie on first load and after clearing cookies, plus the deliberate wrong-password login check.

## What the script exercises against the live stack

- Login page: exactly one `h1`, header/nav/main/footer landmarks, screenshot.
- Registration through the form creates a real account and lands on Projects.
- New-project dialog: focus starts inside the dialog, Tab and Shift+Tab stay inside, Escape closes it and restores focus to the trigger, project creation succeeds.
- Repository connect dialog: Escape closes it; connecting a repository through the form succeeds and the repository appears in the list.
- Add-environment dialog: submitting empty shows the validation error; a valid environment is created.
- New-application dialog: application creation with the connected repository succeeds and the application opens.
- Application page: "No running deployment" empty state renders; the deploy dialog receives focus; queueing a real deployment succeeds and the live logs/events dialog opens automatically; Escape closes it and restores focus; the Logs dialog shows lifecycle content, closes on Escape and restores focus; the Refresh control is clickable.
- Environment variables: navigating from the project environment link keeps the environment name in the heading (`Staging environment configuration`) and points the back link at the project; saving a variable lists it; saving a secret never renders the secret value in page HTML; removing the variable works with the browser confirmation; the back link returns to the project.
- Sign out; a wrong password shows a `role="alert"` error (`invalid email or password`); signing in again with the correct credentials works.
- Mobile viewport 375 x 812: Projects, Project, Application and Login pages have no horizontal overflow; every visible enabled button, link, input, select, textarea and `role="button"` is at least 44 x 44 CSS pixels; the mobile navigation toggle reports `aria-expanded` false then true and exposes the Mobile navigation landmark; the deploy dialog fits the viewport and closes on Escape.
- The run fails on any uncaught page error.

## Not exercised in the browser (blocked or out of scope)

- Runtime controls Scale, Restart, Roll back, Runtime logs, Cancel deployment and the Recharts CPU/memory charts were not exercised. Runtime controls are rendered only when a current release exists, and no `RUNNING` deployment can be produced without Docker, a registry and a Kubernetes agent. The queued test deployment settles to `FAILED` at the real `git ls-remote` step for the placeholder repository. These controls remain verified only by compiler/typecheck and code inspection.
- The production bundle (`npm run preview` or the nginx container) was not clicked through; the browser audit used the Vite dev server. `npm run build` succeeds.
- No external identity provider, email delivery, Kubernetes metrics or container runtime logs were available.
- Automation covers landmarks, single `h1`, focus behavior, `aria-expanded`, target sizes and overflow. No formal screen-reader pass or axe scan was run.

## Issues found during this browser verification and fixed

- `Input`, `Textarea` and `Select` were function components without `forwardRef`, so `react-hook-form` field refs failed with a React warning and focus/registration behavior was unreliable. They now use `forwardRef`.
- No favicon was served (404 request on every page). Added `web/public/favicon.svg` and linked it from `web/index.html`.
- Reloading the app returned HTTP 500 from `POST /api/v1/auth/refresh`: the identity refresh query referenced `refresh_sessions.replaced_by`, which was missing from the embedded forward schema. Added the column to `migrations/0001_initial_schema.up.sql`, deleted the stale legacy `migrations/0001_init.sql` draft and patched the local dev database.
- On mobile the brand link was 28 px wide and the application back link was 16 px high, both below the 44 px target minimum. Both were enlarged, and the script now fails if any visible enabled target is smaller than 44 x 44 px.
- Project creation was originally an inline card rather than the shared accessible dialog. It now uses the shared `Dialog` component and is covered by the focus and Escape checks above.
