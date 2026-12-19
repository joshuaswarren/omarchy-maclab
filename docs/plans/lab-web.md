# The lab's new web and the Docs address

This plan replaces the lab's web pages with a Next.js app, adds the Docs address (`docs.omarchy-mac.org`), and retires what is left of the Rails site. ADR 0007 records the decision; `docs/design/DESIGN.md` is the design. Nothing here is built yet; each ticket is its own pull request ("Tickets", below).

## What the owner decided (2026-12-13 to 2026-12-19)

| # | Decision |
|---|---|
| D1 | The Go web layer and everything Rails go. labd stays as the headless controller and API; Next.js renders every page. |
| D2 | Next.js (App Router), React 19, TypeScript, Tailwind v4, shadcn/ui, TanStack Query for live data. It runs on the mini, behind the existing tunnel, with no edge cache for pages. |
| D3 | The six kinds of viewer stay. Better Auth, in the web, says who a person is (GitHub sign-in, sessions); labd stays the only judge of what they may do (ADR 0007). |
| D4 | Every capability stays. The navigation is rebuilt around tasks, not copied page for page. |
| D5 | All at once: the whole new web is built and tried side by side, then the lab switches in one step. |
| D6 | Desktop first; on a phone a person can see status, follow a job and ask for a Hard reset. |
| D7 | ⌘K palette, keyboard use of tables, live updates on every page, filters kept in the URL, undo toasts where safe, ask-twice for risky actions. |
| D8 | Docs are for contributors and Maintainers: HTML pages in this repository under `docs/site/`, laid out by the same web, live about 2 minutes after merge, never behind the full CI or a Lab release. No CMS and no in-browser editor for now. |
| D9 | Design: "Chartreuse Spectrum", dark only, delicate (Geist, hairlines, 6 px radii), a colour per Mac, tinted panels and soft glow. Performance is shown as charts, each with a table view. |
| D10 | Rails goes first and quickly; everything it held is shown to be in the lab. |
| D11 | The first checkpoint is the theme plus Fleet, a job and Performance, live for review; no separate mockup round. |
| D12 | `docs/` (ADRs, spec, history, acceptance) stays Markdown in the repository; the Docs address links to it. |
| D13 | Only Admin acts on a Mac without a Lease (ADR 0008). |
| D14 | Sign-in is GitHub only; anyone may sign in and has no role until one is granted. A session ends after 30 days unused. No passkey or second factor for now. |
| D15 | Lab tokens for `lab` and MCP stay in labd. |
| D16 | The migration is carried to the end in one continuing run with the owner; no ticket is parked. The side-by-side week and the clean-up release after the switch are steps of it. |

Three answers were adjusted to fit rules already in this repository, and the owner accepted them:

- **The side-by-side week runs at `/next` on the Lab address**, signed in through the new web and gated by labd to M team and up. It does not use a second hostname behind Cloudflare Access: ADR 0005 makes the lab's sign-in the only gate, and `next.lab.omarchy-mac.org` falls outside the Free plan's certificate.
- **The Rails dump follows cutover steps 21 and 29**: checked, then deleted after Confirmed, never kept in the long-term backup, because the terms keep no copy of the lab's data past six months.
- **End-to-end tests run against a real labd on loopback with seeded data**, as the cutover tests already do, not a fake labd.

Six more were adjusted when the design was checked against the code (2026-12-19), for the owner to see:

- **The at-the-Mac macOS run stays as it is**, outside the Lease rule: the lab's own job does the work and needs the Mac free of Leases (ADR 0008).
- **Nothing calls into the web.** labd keeps the time before which a person's sessions no longer count, and the web asks labd for these cuts. The web has no private endpoint for labd to call.
- **`lab sign-in <mac>`'s browser step becomes an approval by a signed-in person**, not a GitHub round trip of labd's own.
- **Phase 3 does not wait for the checkpoint.** Pages are built while the first three screens are reviewed; the corrections go into the theme and shared parts.
- **A Lab-owned Mac's first baseline is Admin's to run.** A Mac with no baseline takes no Lease, so under the Lease rule nobody else can. A Volunteer's Mac still gets its own from the lab.
- **A job never waits for a Lease.** A Lease's end cancels its holder's queued jobs, as today; the person takes a Lease and submits again.

## Shape

```
One Cloudflare tunnel (ADR 0005). cloudflared routes by hostname and path, never by method.

lab.omarchy-mac.org
  to labd (unix:/var/lab/run/labd.sock, as today):
    /api/*                  Lab tokens (lab, MCP), Macs, the Builder, omarchy-m-test uploads, exports
    /join  /install  /install/*  /healthz
    /reports/{id}/deletion  the one browser page labd keeps: see "Old report links"
  to the web (unix:/var/lab-web/web/web.sock): every other path, sign-in (/auth/*) included
docs.omarchy-mac.org   to the web, every path
maclab.omarchy.org     to labd, which answers 421 to API calls and 308s the rest, as today

browser ──▶ web only. It never calls labd.
web (Node, its own launchd job and user `_labweb`)
  Better Auth at /auth/*: GitHub sign-in, sessions in /var/lab-web/data/auth.db
  calls labd over unix:/var/lab-web/run/labd.sock, with a Web pass for a signed-in person
  asks labd twice a minute which sessions no longer count
  relays labd's live stream to the browser at /live
  reads docs pages from /var/lab-web/docs/current/
labd
  decides everything: people, roles, Leases, Blocked and Forgotten, Lab tokens, Mac and Builder secrets
  keeps no browser session, cookie or CSRF of its own from the switch on
  never calls the web
```

### Who a person is, and what they may do

**Better Auth** (in `web/`, `basePath` `/auth`, version pinned) runs the GitHub sign-in and the browser's session.

- **Identity only.** GitHub is asked for no scope. The store keeps the GitHub numeric id (the account's id for the provider) and the handle. It keeps no e-mail address (Better Auth needs one, so a placeholder under `.invalid` is made from the id), no GitHub token, no browser name and no address.
- **The person's key** is the GitHub numeric id, the one labd keys People on. It is read from the provider's account record, never from a field a person can change.
- **The store** is SQLite in `/var/lab-web/data/auth.db`: Node's own `node:sqlite` if Better Auth's migrations run on it, else `better-sqlite3` with its macOS binary shipped and checked. The web brings its tables up to date itself when it starts; nothing is run by hand on the mini.
- **The store is not backed up.** It holds nothing a sign-in does not make again: lose it and everyone signs in once more. Roles, Leases and tokens are labd's. So no session token ever sits in a backup, and the mini's backups, which run as labd's user, need no way into the web's folder.
- **Session secrets.** Better Auth keeps a session's token in the store unhashed, and cannot be made to hash it. The cookie carries the token signed with the web's secret, and the secret is not in the store, so a row copied from the store signs nobody in. For that to hold, Better Auth's bearer plugin is never turned on.
- **Lifetime.** A session ends after 30 days unused (30 days, pushed forward daily on use). The cookie cache is off, so an ended session stops at its next request.
- **Only what sign-in needs is open.** Better Auth's other routes (changing the profile, linking accounts, and the like) are closed.
- **Limits.** Better Auth's own rate limit stays on, counted by the browser's address from the tunnel's header.

**A Web pass** goes with every call the web makes to labd for a signed-in person. It is a JWT the web signs with its own Ed25519 key (`/var/lab-web/secrets/pass.key`, `_labweb` only, 0600), made fresh for each call:

- algorithm EdDSA, and a type of its own;
- issuer the web, audience `labd`, good for at most 60 s, with a unique id;
- the GitHub id, the Better Auth session's id, and when that session began;
- the method and path of the one request it is for.

**labd checks the pass** before anything else:

- only on the web's socket, never on the tunnel's;
- signed by a key in `/var/lab/secrets/web-pass.pub`, which may hold two for a key change, with exactly that algorithm and type;
- every claim: issuer, audience, made after labd started, not expired, not used before, this request's method and path;
- the person is known to the lab and not Blocked, and the session began after the person's record did and after their last cut.

Then labd treats the caller as that person: roles, Leases and ADR 0008 exactly as for any caller, and the session's id in every action's log line. A refusal tells the web why in a form it can act on (the session has ended; the person is Blocked). A call with no pass is a signed-out viewer's.

**The web's own pass** names no person. labd accepts it only for the web's own calls: telling labd of a sign-in or of a session that ended, and asking for cuts.

**Sign-in is told to labd first.** Before a session is made, the web tells labd the GitHub id and handle. labd makes or updates the person as its own sign-in does today (handle and last seen; marks untouched) and refuses a Blocked account with its one sentence. A Forgotten account that returns is a new person; a Blocked one, once Forgotten, stays Blocked (spec section 14).

**Cuts.** labd stays the judge of whether a session still counts, without keeping sessions.

- Per person it keeps the time before which no session counts. Block, End all access, "Sign out everywhere" and Forgotten set it, and end the person's open streams as today.
- It keeps a short list of cuts. The web asks for it twice a minute and when it starts, deletes those sessions (for Forgotten, the whole account), and acknowledges; labd then drops the entry. The mini's check reports a cut left unacknowledged for a day.
- A person ending one of their own sessions: the web tells labd that session's id first, under its own pass, then deletes it. labd keeps an ended session's id for as long as a pass could still name it, refuses such a pass in the same transaction as any write it guards, and ends that session's streams.
- A cut carries its time. The answer to the sign-in call carries a cut the web has not acknowledged yet, and the web applies it before it makes the new session: for Forgotten, the old account is erased first. Applying a cut deletes only sessions begun before its time and erases only an account made before its time. So a late acknowledgement never touches a newer account or session, whichever comes first, the poll or the sign-in.

So a cut holds at once, with the web stopped, and nothing ever calls into the web.

**Writes** are server actions of the web. One check in front of every route of the web refuses a write unless its `Origin` is the Lab address or, when there is none, `Sec-Fetch-Site` is `same-origin`. Next.js's own check for server actions stays on behind it, and a test fails when a writing route skips the check. Better Auth checks its own routes. The browser holds no token for labd.

**Reads from the browser** (TanStack Query) go through one GET-only relay of the web, which passes on only the routes the contract marks for it, `private, no-store`.

**The live stream** is a web route, `/live`, that relays labd's `/api/stream` under the person's pass. labd filters it as today and ends it at a cut or a change of role. Its 15 s keepalive is kept under the edge's 125 s limit.

**`lab sign-in <mac>`** keeps its command, its Lab token, its ten minutes, the Mac's challenge and every recheck. Its browser step changes: where labd sent the browser through GitHub on its own and made no session, the web's `/sign-in/mac/{id}` now shows a signed-in person which Mac and which account, and they approve once. The approving person must be the account the command's Lab token belongs to.

**Lab tokens** are made and revoked from the account page through the web, and used straight against `/api/*` by `lab` and MCP, as today. Making a Lab token, storing a Join command and approving a request to lend each check today that the asking browser session still exists; each comes to check the pass's session instead, in the same step that writes.

**GitHub stays in labd too**, for what is not the browser's sign-in: looking a handle up, refreshing one, and checking a Mac's sign-in.

**At the switch** everyone signs in once more; Lab tokens keep working. The GitHub OAuth app takes up to ten callback addresses, so the old one and the new ones (`/next/auth/callback/github` for the side-by-side week, `/auth/callback/github` after) stand side by side until the clean-up. (GitHub's page for creating an OAuth app says ten. Should the app's settings offer one field only, GitHub also accepts a `redirect_uri` that is a sub-path of the registered callback, and the web's callbacks are then placed under labd's.)

### Sockets and users

- labd stops treating every Unix connection as the tunnel (`listen.go`): each listener is named. The tunnel's socket keeps `CF-Connecting-IP`. The web's socket takes the caller's address only from `X-Lab-Client-IP`, which the web sets from the tunnel's header, and it takes Web passes.
- labd treats a request on the web's socket as one for the Lab address over HTTPS, as it treats the tunnel's (`edge.go` host and scheme checks).
- The web runs as its own user, `_labweb`. `/var/lab` stays 0700. A new `/var/lab-web` (root, 0755) holds:
  - `run/`: labd's user, group `_labweb`, 0750. labd makes `labd.sock` there, 0660.
  - `web/`: `_labweb`, group `lab`, 0750. The web makes its sockets there, 0660: `web.sock` for the root build and, until the clean-up, `web-next.sock` for the preview. `cloudflared` keeps running as `lab:lab`, as `deploy/org.omarchy-mac.lab.cloudflared.plist` has it, so it can reach the socket and nothing new is granted.
  - `docs/`: labd writes, group `_labweb` reads, 0750.
  - `data/` and `secrets/`: `_labweb` only, 0700.

  The web cannot read `/var/lab/data` or labd's secrets.
- Two processes of the web run during the side-by-side week, each its own launchd job and socket: the preview build and the root build. Only one signs people in at a time, the preview until the switch and the root build after; the other runs with sign-in off (before the switch the root build serves only the Docs address). So one sign-in store is in use and one process asks labd for cuts.
- Next's standalone output cannot run under a custom server. So the release carries the web's production build and its production dependencies, made with `pnpm --filter ./web deploy --prod dist/web` from a root `pnpm-workspace.yaml` that lists `web`, plus a small custom server, `web/server.mjs`, that listens on the Unix socket. `release/check.sh` bounds its size.
- The Docs address never sees a session: its pages need no sign-in, and the cookie is host-only on the Lab address.

### Old report links

- **`/reports/{id}/deletion`** stays labd's own small page, and the only browser page labd keeps. `GET …?token=…` shows the form and `POST` to the same address deletes: `no-store` and `no-referrer`, the token only in the form body, the wrong token a 404. The link's token is the credential, and labd's same-origin check guards the form; no session is involved. The pages move out of `internal/web` into `internal/linkpages` with the theme's CSS, so deleting a report never depends on Node, the one link that must work while the web is down. Today the form posts to `/reports/{id}`; that stays until the switch.
- **Every other `/reports/*` address is the web's.** `/reports/{id}` opens the report at `/results/reports/{id}` under the viewer's own identity, so a Maintainer still sees a Hidden report and everyone else gets "not found", with nothing to tell a Hidden report from an unknown one. `release/smoke.sh` checks both through the web.

## Navigation

The top bar has Lab | Docs, the sections below, ⌘K search and the person's menu. What a viewer cannot reach is not shown. labd's answers decide it: a page labd refuses is a 404 in the web, or the sign-in page for a signed-out viewer, as today.

| Section | Replaces today's | Who |
|---|---|---|
| Home | `/` (install, what the lab is) | anyone |
| Fleet | `/macs`, `/macs/{name}`, `/my-macs*` (with a Volunteer deleting their Mac's records), `/boot`, live screen and logs, a Volunteer's macOS set-up | M team and up; a Volunteer sees their own Macs and who holds a Lease on them until when (spec "Records"). Done stays a Maintainer's or the lending Volunteer's (`mayHands`); a Compare's Publish stays Maintainers' |
| Jobs | `/jobs` (list: M team and up), `/jobs/{id}` (scoped as today) | as today |
| Results | `/matrix`, `/models*`, `/features*`, `/gaps`, `/aurora`, `/reports*` (with Maintainers' show and delete), `/data`; `/compares*` | anyone; published Compares to anyone, the rest Maintainers |
| Performance | `/performance*` | anyone, by Configuration with matched macOS results and coverage (spec "Performance"); per-Mac charts M team and up |
| Builds & Releases | `/builds`, `/builds/sets`, `/candidates*`, `/releases` | as today per page |
| People & Access | `/people`, `/me`, `/lend`, `/lend/confirm`, changed-terms acceptance | as today per page |
| Status | `/status`, `/terms` | anyone |

Charts (D9):
- **Public:** performance trends per Configuration and cores, benchmark comparison across kernels with deltas, the results matrix as a heatmap.
- **M team and up:** boot latency per Mac over time, a fleet timeline of busy, idle, Needs hands and recovering.
- Each chart has a "table" toggle.

Live (D7):
- Viewers whom labd streams to follow `/api/stream` and refetch on reconnect.
- Every viewer's page also refetches every 60 s while visible, because labd may drop an event without dropping the stream.
- Viewers labd does not stream to get only the 60 s refresh: signed out (`/api/stream` answers 401) or signed in with no role (403).

## Phases

### Phase 0: Rails retired (days, before anything else)

The cutover itself is closed. The owner's own record of the day, kept on their Mac by `scripts/cutover/day`, shows steps 18 to 32 done between 2026-11-20 and 2026-11-21: the final import and its three checks passed (step 22), the lab opened (25), Confirmed (28), the Railway project and the dump deleted (29), the old repository archived (30). The old repository is archived and points here, and the Railway project is gone. What is left is the record in this repository, and the Rails code.

0.1 **The cutover's record.** The repository holds no record that the cutover was closed: only the rehearsal import of 2026-11-19. A dated record goes into `docs/acceptance/`, and the spec's cutover table gets its dates:
- the steps and when each was done, from the owner's record of the day;
- what can still be checked from outside: the old repository archived and pointing here, the old name answering 308, the Railway project gone;
- what the lab's own stores show today, as a cross-check with counts and ids only: the reports from before the import, the ids missing from that range, and for each the lab's record of how it was deleted.

No row-by-row comparison with the old database is possible or owed: the import's three checks made it on the day, and step 29 deleted the dump and the old database, as the spec orders. There is no re-import: `labd import` refuses a store that holds data, and that refusal stays.

0.2 **Code out**, after a green `scripts/parity-gate` run is recorded in `docs/acceptance/`. In one pull request, these go:
- `site/` and `scripts/parity-gate`
- `internal/repotest/paritygate_test.go`, `internal/server/page_parity_test.go`, and what else reads `site/` (`internal/repotest/railscases_test.go`, the Rails cases in `internal/reports/published_test.go`)
- the parity lines in `scripts/ci-local`, and `site` in `.github/scripts/changes`
- the `site` CI job, the only one that needs Ruby
- the lines in AGENTS.md and README.md that name `site/`

`cmd/labd/import.go`, `internal/oldsite` and their committed-SQL tests stay as long as the importer does. The one test that needs a real PostgreSQL moves to a small job of its own. `internal/repotest/layout_test.go`, `.github/scripts/labd-smoke.sh` and `release/smoke-local.sh` lose their `site/` and Rails-page expectations in the same pull request.

Gate: the record is in the repository, `site/` is gone and CI is green.

### Phase 1: rules and a headless labd

1.0 **Rules first.**
- AGENTS.md ("No … Node build chain"), and spec sections 2 (stack), 5 (labd's listeners, "The interface", signed-out pages), 6 ("Cache", "The tunnel") and 11 (the release) are rewritten to match ADR 0007.
- No Node code lands before this.

1.1 **Lift what Macs and links depend on out of `internal/web`.**
- Roles go to their own package, and the terms text to `internal/terms`.
- The terms must stay byte for byte with the same digest, because a changed digest stops Volunteers' jobs and Leases.
- The report-deletion pages go to `internal/linkpages`, and their form posts to the deletion address itself.
- `release/build.sh`, `release/check.sh` and `internal/repotest/layout_test.go` follow the move. A test pins the digest.

1.2 **Contract.**
- `api/openapi.yaml` covers every route the web calls.
- A Go test compares it with the route table and the `internal/api` types.
- `web/` generates its types from it.

1.3 **Missing JSON**, for what is form-only today:
- People and roles
- `/me` tokens and sessions
- Requests to lend and their confirmation
- a Volunteer's pause, limit and leave
- hiding reports
- Macs by Chip
- Releases and `/status`
- changed-terms acceptance
- a Maintainer's show and delete of a report, and a Volunteer's deletion of their Mac's lab-published reports from its current enrollment, as `page_my_macs.go` limits it today
- a Volunteer's macOS set-up
- Done, for whoever may press it today (`mayHands`): the JSON route refuses the lending Volunteer today

- the rest of what a form gives today: renewing a Lab token, revoking another person's, signing a Mac out, a Mac's handle, its "counted" mark and (Admin) its window, withdrawing or declining a request to lend and a person's cap, publishing a Compare or a job's report, cancelling a build, the package sets and candidates

The contract carries the list of every page route labd serves today, each with the JSON route and the page of the web that replace it; a test fails when one is missing, and the list is ticked off before the switch. Existing endpoints, such as verdicts, are reused, not duplicated. Each keeps its form's access rule and ask-twice step. Also `GET /api/me`: the person, their role (Admin and Maintainer told apart), their Leases and the actions they may take.

1.4 **Named listeners.**
- The web's socket and its rules above, tested like the tunnel's socket.
- `scripts/mini/setup` creates `_labweb` and `/var/lab-web`.
- `scripts/mini/edge-facts` and its gate count the sockets by name, no longer "one socket".

1.5 **Docs fetch.** `POST /api/docs/hook`:
- **Checks before anything else:** GitHub's HMAC, the exact repository and `refs/heads/main`, and a delivery id never seen before (kept for 7 days). It answers 202 at once.
- **Fetch:** in the background it downloads that commit's tarball (the repository is public).
- **Publish only forward:** fetches run one at a time; just before the swap the commit must still have the current one as its ancestor, or it is dropped.
- **Bounded extraction:** only `docs/site/`, regular files only, no links, no `..`, at most 20 MB and 2,000 files. It goes to `/var/lab-web/docs/<sha>/` and `current` is swapped atomically. The last 5 are kept.
- **By hand:** `lab docs sync` does the same for the owner.

Gate for 1.0 to 1.5: rules merged, the terms digest unchanged, the contract test passing, every page's data reachable as JSON, and the docs hook passing replay, wrong-ref, traversal and size tests against `bin/fake-github`.

1.6 **Only Admin acts without a Lease** (ADR 0008), in two steps.

- **One place decides, first.** About twenty places in labd decide for themselves today whether a person may act on a Mac: `fence()` and its nine callers, `mayDoLocked`, `lab exec`, taking a job and starting it (`lease.go`'s start rule, `runner.go`), retries, the boot flow, both resets, the live screen and journal, Compares, Performance reruns, Installed runs, freeze-entry, Promotion, recovery mode, `lab sign-in`, agent update, and the pages' own copies. Each comes to ask one function, with no change in behaviour, pinned by a table test of every act for every kind of caller. The test harness gains an Admin beside its Maintainer.
- **Then the rule changes there**, as ADR 0008 lists it: what needs the person's own Lease, what Admin may do on a free Mac, what needs none, and the lab's own work untouched. Each act Admin takes without a Lease is one line to the Lab group and in labd's log; a `lab exec` is in the Exec record marked as run without a Lease. A refusal for lack of a Lease says how to take one.
- **Jobs.** A job is taken only under the person's own Lease, or from Admin on a free Mac. A Lease's end cancels its holder's queued jobs, as today, and the same rule holds when the job starts: a person's job starts under their own Lease, Admin's also on a free Mac. A job that reaches its start otherwise is cancelled with words that say to take a Lease and submit again: none waits.
- **No baseline, no Lease.** A Mac with no baseline takes no Lease, so the first baseline of a Lab-owned Mac is Admin's to run. A Volunteer's Mac gets its own from the lab, as today.
- **The serial console stays out of the lab**: its routes answer as today, 410 to whoever could reach them, and are no act of the rule.
- **Follows in the same pull request:**
  - the spec ("Access to a Mac, in three rules", "The Lease", and the other lines that state the old rule), the README, the `lab` usage and the MCP tool descriptions;
  - the tests that pin the old rule, and the about 150 that have a Maintainer act on a free Mac without a Lease;
  - the gate tests `h02-exec-lease` and `h11-exec-record-readers`, which turn round: Admin passes on a free Mac and is recorded, a Maintainer without a Lease is refused. Their fixture gains a plain Maintainer; today its only signed-in Maintainer is the Admin.
- `/api/auth` keeps its `role` word for older `lab` versions; its `kind`, and `/api/me`, tell Admin from Maintainer.

1.7 **Web passes in labd**, in four steps.

- **Passes.** Verification on the web's socket as "Who a person is" lists it, the two-key file, refusals the web can act on, streams indexed by person and session. `bin/hardening-probe` learns to mint passes with a test key, standing in for the web.
- **Sign-in and cuts.** The web's own pass; the sign-in call that makes or updates the person; the time before which a person's sessions no longer count, set by Block, End all access, "Sign out everywhere" and Forgotten; a single session reported ended; the cut list, each cut with its time, and its acknowledgement.
- **`lab sign-in <mac>`.** The two calls the web needs: read a pending sign-in, and approve it once, under the person's pass.
- **No more leaning on `browser_sessions`.** Making a Lab token, storing a Join command and approving a request to lend take their liveness from the pass's session, in the same transaction as the write. Confirmations that counted "N browsers" say "every browser session".

labd's own browser sign-in keeps working beside all of this until the switch, for the old pages.

Gate for 1.6 and 1.7:
- the table test holds the new rule, and every one of the lab's own actors still runs;
- a pass is refused on the tunnel's socket, expired, used twice, for another request, with an unknown key, or for a Blocked person;
- after a cut, the person's next request is refused and their streams have ended, with the web stopped;
- every test of tokens, Join commands and lending passes with labd's browser sign-in turned off.

### Phase 2: the web, first checkpoint (D11)

2.1 **Skeleton.**
- `web/` with Next.js, pnpm and a frozen lockfile.
- The theme from `DESIGN.md` as Tailwind v4 CSS variables, and shadcn components restyled once.
- Geist fonts served by the web itself.
- Better Auth as "Who a person is" lists it: GitHub for identity only, its SQLite store brought up to date at start, the call to labd before a session is made, the Web pass signer, the cut poll, and `/live`.
- Under `/next`, Next.js strips its base path from what a route handler sees, which breaks Better Auth's own base path. The preview build puts the prefix back before Better Auth's handler, keeps its own cookie name, and is tested signing in at `/next`.
- A Content Security Policy with a per-request nonce, so pages render on request.

2.2 **Shipping.**
- **Two builds in the Lab release:** `web-next`, with `basePath=/next`, for the Lab address during the side-by-side week, and `web`, with no basePath, for the Docs address and, after the switch, the Lab address. Each comes with its static assets and `server.mjs`.
- **Node:** a Node binary pinned by version and SHA-256 (`release/node-pin`, the current LTS).
- **On the mini, in three steps**, because auto-deploy runs the Deploy that is installed: the release that first carries the web is deployed by a Deploy that has never heard of it.
  1. *Deploy learns the web and activates nothing.* When a release carries the web and the mini is set up for it, Deploy installs the web's launchd files (`deploy/org.omarchy-mac.lab.web.plist` and the preview's), switches labd and the web together, checks the web's health, and on failure rolls both back and holds the version. On a mini not set up yet it says so and deploys labd as today. It takes what the release carries: the clean-up release, which drops the preview, is deployed by this same Deploy, which unloads the preview's job, and loads it again on a way back. A test walks Deploy across releases: a jump over several, the preview's end, and a rollback across it.
  2. *The mini is set up for the web.* `scripts/mini/setup`, run again, makes the web's user and folders, the web's Ed25519 key pair with the public half in labd's `web-pass.pub`, and the Better Auth secret. `scripts/mini/sign-in` copies labd's GitHub values to the web, on the mini. All of the web's secrets are in `/var/lab-web/secrets/`, for the web's user only; none is typed, shown or leaves the mini.
  3. *The web runs.* The next Deploy starts both jobs. The dead-man switch and `scripts/mini/check` watch them, and the tests that pin the mini's daemons and accounts follow.
- **Release check:** `release/check.sh` checks that the Darwin bundle starts, on a macOS runner in `release.yml` and in a macOS job in `tests.yml`. The Linux runners cannot start it.

2.3 **Tunnel.**
- This comes after the shell: the preview admits only M team and up, by labd's word, so `/next` is never open to anyone else. The owner adds the preview's callback to the GitHub OAuth app before the Deploy that opens it.
- `deploy/cloudflared.yml` gets the path rules above, `/next` → `web-next`, and the Docs address → `web`. Every other page path still goes to labd. cloudflared's `path` is a regular expression matched anywhere in the path, so every rule is anchored at both ends.
- DNS for the Docs address goes through `scripts/cloud/tunnel.sh`.
- `internal/minitest/tunnel_test.go`, which allows only `hostname` and `service` today and exactly three rules, pins the new rules, their order and their anchors.

2.4 **Shell and three screens.**
- The top bar, ⌘K, live connection and the person's menu.
- Fleet, with the job side panel, live log and screen.
- A job page.
- Performance, public and M-team views.

Checkpoint: the owner reviews these at `lab.omarchy-mac.org/next`. Corrections go into the theme and the shared parts; the pages of Phase 3, built meanwhile, follow them.

### Phase 3: every page

3.1 Results (matrix heatmap, models, features, gaps, Aurora, reports with the deletion confirmation, compares, data).
3.2 Builds & Releases (builds, sets, candidates, releases, the boot flow).
3.3 People & Access (people, `/me`, lend and its confirmation, changed terms, My Macs and macOS set-up, the join and install pages' human text).
3.4 Home, Status, terms, sign-in states, 404 and Dark pages.
3.5 Phone widths for Fleet, a job and Hard reset (D6); keyboard and ⌘K actions everywhere (D7).

Tickets in 3.x touch separate routes and can run in parallel. They start once the shell is in, without waiting for the checkpoint: its corrections go into the theme and shared parts.

### Phase 4: the Docs address

4.1 **Layout.** The docs shell from `DESIGN.md`:
- a sidebar from the folders (`docs/site/<section>/<page>.html`, order and titles in `docs/site/nav.json`)
- breadcrumbs and an "On this page" list from the headings
- previous and next links, and the last-updated date from the commit
- search built from the pages
- links to `docs/` files on GitHub where a page cites an ADR or the spec (D12)

4.2 **Rendering.** Each page is an HTML article body run through an allowlist sanitiser:
- **Removed:** scripts, inline handlers, iframes, forms and styles.
- **Links:** `http(s)` and relative only.
- **Custom elements:** a small set gives callouts, code blocks with copy, and charts from inline JSON checked against a schema.

4.3 **Fast lane.**
- **Docs-only pull requests:** `changes` in `tests.yml` gates every job, including those that run unconditionally today, so a docs-only pull request runs only `docs-check`. It checks valid HTML, links, nav entries, the chart schema, and that no page holds an IP address, hostname, token-like string or e-mail. `CI result` is green in under a minute.
- **No release:** `release.yml` gets `paths-ignore: docs/site/**`, so a docs-only merge makes no Lab release.
- **Publishing:** the GitHub webhook points at the docs hook.

4.4 **Seed.** About 20 pages from what exists: the lab README, lab test, the Builder, the deployment runbook, hardware validation, the new-install checklist, the power ladder, kernel lanes, encrypted Macs and the glossary. Agents write them as pull requests for the owner to merge. Drafts are open pull requests; `pnpm docs` shows them locally.

Gate: a docs-only pull request is live within 2 minutes of merge, with no Lab release; a page with `<script>` or a `javascript:` link renders without it.

### Phase 5: side by side, then the switch (D5)

5.1 **Side-by-side week.** A week of daily use at `/next` by the owner and the M team, with a list of what is wrong. Tests cover URL filters, undo and the D12 links.

5.2 **Before the switch.**
- The gate tests that sign a person in through labd's pages, or fetch a page from labd, move first: the hardening gates' shared helpers (`lib.sh`) and the tests that use a browser session and post to labd's forms (`h02`, `h07` to `h11`, `h13`, `h14`) call labd's JSON through Web passes that the probe mints, and under `--lab`, where the owner pasted labd's session cookie, each says which end-to-end check of the web took its place; the front-door tests that fetch a page or ask labd for a made-up page path (`fd08`, `fd09`, `fd13`, `fd16`), `scripts/mini/page-times`, the smoke scripts and the layout test check the web's pages or labd's JSON. `tools/fake-mini`, which signs a Volunteer in and walks the lend forms for the Out-of-band gate, moves to JSON under a probe-minted pass. `release/smoke.sh` posts the deletion to the deletion address. The `omarchy-m-test` wire test in CI, which opens a report's page on a bare labd, and the Out-of-band gates' helper that reads the Status page, read labd's JSON. labd gains a switch that serves no page of its own but the report-deletion ones. Every gate, smoke script and CI job passes with labd's browser sign-in and its pages turned off.
- The edge's page-cache rules in `scripts/cloud/edge.json` are turned off (assets stay cached), with the rule that skips the cache for labd's session cookie, and the change is checked.

5.3 **The switch.** One Lab release whose `cloudflared.yml` sends every page path of the Lab address to `web`, `/auth/*` included, and in which labd stops accepting its own browser sessions and serves no page of its own but the report-deletion ones, so that one way in is left. The owner has added the new callback to the GitHub OAuth app beforehand.
- **Rollback:** the previous Lab release, which still has the Go pages.
- **Deploy before the switch:** `scripts/mini/deploy` gains `--rollback VERSION`. It holds any version it rolled back from, whether the owner asked or a failed health check did, so auto-deploy does not take it again until the owner clears the hold.

5.4 **After.** In the next release:
- `internal/web/`, the page handlers and their tests, and `web-next` are deleted.
- labd's browser sign-in goes for good: the GitHub web flow, `/sign-in`, `/sign-out`, `/auth/github/callback`, the session cookie and its CSRF. `browser_sessions` is emptied and never read again; the table stays, because labd's migrations only ever add, so that the release before can always run. labd keeps its GitHub lookups and the Macs' sign-in, and its same-origin check for the report-deletion form. The owner then removes the old callbacks from the GitHub OAuth app, a ticket of its own.
- `.github/scripts/labd-smoke.sh`, `release/smoke-local.sh` and `internal/repotest/layout_test.go` check the web's pages and assets instead of labd's templates and static files.
- The cutover day's own scripts (`scripts/cutover/day`, `back`, `confirmed`) and the day's test in `internal/carrytest` walked labd's sign-in for a day that closed on 2026-11-21. They leave here; the other tests beside it stay, and the record of the day stays in `docs/acceptance/`.
- Spec section 9 ("What a visitor sees") is updated to the new pages.

## Tickets

The spec is [#119](https://github.com/omacom/omarchy-maclab/issues/119); each ticket is one of its sub-issues, with its blockers set as GitHub dependencies. A ticket is unblocked when every ticket it is blocked by is closed. "Owner" marks a ticket with a step only the owner can take.

### Phase 0: Rails retired

| Ticket | Issue | Blocked by | |
|---|---|---|---|
| Put the cutover's closing record in the repository | [#120](https://github.com/omacom/omarchy-maclab/issues/120) |  |  |
| Confirmed takes the opening day's proof for check 2 | [#121](https://github.com/omacom/omarchy-maclab/issues/121) |  | not needed: Confirmed was written on 2026-11-21 |
| Confirmed: checks 1 to 5 and the owner's dated line | [#122](https://github.com/omacom/omarchy-maclab/issues/122) | [#120](https://github.com/omacom/omarchy-maclab/issues/120), [#121](https://github.com/omacom/omarchy-maclab/issues/121) | done 2026-11-21 |
| Take the Rails site out of the repository | [#123](https://github.com/omacom/omarchy-maclab/issues/123) |  |  |
| Delete the old site's data and archive the old repository (cutover steps 29 and 30) | [#124](https://github.com/omacom/omarchy-maclab/issues/124) | [#122](https://github.com/omacom/omarchy-maclab/issues/122) | done 2026-11-21 |

### Phase 1: rules and a headless labd

| Ticket | Issue | Blocked by | |
|---|---|---|---|
| Rules first: the spec and AGENTS.md allow the new web | [#125](https://github.com/omacom/omarchy-maclab/issues/125) | [#120](https://github.com/omacom/omarchy-maclab/issues/120), [#123](https://github.com/omacom/omarchy-maclab/issues/123) |  |
| Lift roles, the terms and the report-deletion pages out of the page layer | [#126](https://github.com/omacom/omarchy-maclab/issues/126) |  |  |
| One place decides whether a person may act on a Mac | [#127](https://github.com/omacom/omarchy-maclab/issues/127) |  |  |
| Only Admin acts on a Mac without a Lease | [#128](https://github.com/omacom/omarchy-maclab/issues/128) | [#127](https://github.com/omacom/omarchy-maclab/issues/127) |  |
| Name labd's listeners and add the web's socket | [#129](https://github.com/omacom/omarchy-maclab/issues/129) | [#125](https://github.com/omacom/omarchy-maclab/issues/125) |  |
| Web passes: labd takes the web's word for who is calling | [#130](https://github.com/omacom/omarchy-maclab/issues/130) | [#129](https://github.com/omacom/omarchy-maclab/issues/129) |  |
| Sign-in, cuts and Forgotten for the web's sessions | [#131](https://github.com/omacom/omarchy-maclab/issues/131) | [#130](https://github.com/omacom/omarchy-maclab/issues/130) |  |
| lab sign-in <mac>: the approval moves to a signed-in person | [#132](https://github.com/omacom/omarchy-maclab/issues/132) | [#130](https://github.com/omacom/omarchy-maclab/issues/130), [#128](https://github.com/omacom/omarchy-maclab/issues/128) |  |
| Lab tokens, Join commands and lending no longer lean on labd's browser sessions | [#133](https://github.com/omacom/omarchy-maclab/issues/133) | [#131](https://github.com/omacom/omarchy-maclab/issues/131) |  |
| The API contract between labd and the web | [#134](https://github.com/omacom/omarchy-maclab/issues/134) |  |  |
| /api/me: the person, their role, their Leases and what they may do | [#135](https://github.com/omacom/omarchy-maclab/issues/135) | [#134](https://github.com/omacom/omarchy-maclab/issues/134), [#127](https://github.com/omacom/omarchy-maclab/issues/127), [#128](https://github.com/omacom/omarchy-maclab/issues/128), [#130](https://github.com/omacom/omarchy-maclab/issues/130) |  |
| JSON for People and roles | [#136](https://github.com/omacom/omarchy-maclab/issues/136) | [#134](https://github.com/omacom/omarchy-maclab/issues/134), [#130](https://github.com/omacom/omarchy-maclab/issues/130) |  |
| JSON for a person's own account | [#137](https://github.com/omacom/omarchy-maclab/issues/137) | [#134](https://github.com/omacom/omarchy-maclab/issues/134), [#130](https://github.com/omacom/omarchy-maclab/issues/130), [#133](https://github.com/omacom/omarchy-maclab/issues/133) |  |
| JSON for lending a Mac and for changed terms | [#138](https://github.com/omacom/omarchy-maclab/issues/138) | [#134](https://github.com/omacom/omarchy-maclab/issues/134), [#130](https://github.com/omacom/omarchy-maclab/issues/130), [#133](https://github.com/omacom/omarchy-maclab/issues/133) |  |
| JSON for a Volunteer's own Mac | [#139](https://github.com/omacom/omarchy-maclab/issues/139) | [#134](https://github.com/omacom/omarchy-maclab/issues/134), [#130](https://github.com/omacom/omarchy-maclab/issues/130) |  |
| JSON for reports' hide, show and delete, Macs by Chip and Status | [#140](https://github.com/omacom/omarchy-maclab/issues/140) | [#134](https://github.com/omacom/omarchy-maclab/issues/134), [#130](https://github.com/omacom/omarchy-maclab/issues/130) |  |
| JSON for Releases, builds, candidates, a Mac's marks and publishing | [#174](https://github.com/omacom/omarchy-maclab/issues/174) | [#134](https://github.com/omacom/omarchy-maclab/issues/134), [#130](https://github.com/omacom/omarchy-maclab/issues/130), [#128](https://github.com/omacom/omarchy-maclab/issues/128) |  |
| The docs hook: labd fetches the docs pages when main changes | [#141](https://github.com/omacom/omarchy-maclab/issues/141) | [#129](https://github.com/omacom/omarchy-maclab/issues/129) |  |

### Phase 2: the web, first checkpoint

| Ticket | Issue | Blocked by | |
|---|---|---|---|
| The web's skeleton | [#142](https://github.com/omacom/omarchy-maclab/issues/142) | [#125](https://github.com/omacom/omarchy-maclab/issues/125) |  |
| The web calls labd | [#143](https://github.com/omacom/omarchy-maclab/issues/143) | [#142](https://github.com/omacom/omarchy-maclab/issues/142), [#134](https://github.com/omacom/omarchy-maclab/issues/134), [#130](https://github.com/omacom/omarchy-maclab/issues/130), [#140](https://github.com/omacom/omarchy-maclab/issues/140) |  |
| Sign in with GitHub through the web | [#144](https://github.com/omacom/omarchy-maclab/issues/144) | [#143](https://github.com/omacom/omarchy-maclab/issues/143), [#131](https://github.com/omacom/omarchy-maclab/issues/131) |  |
| The live stream through the web | [#145](https://github.com/omacom/omarchy-maclab/issues/145) | [#144](https://github.com/omacom/omarchy-maclab/issues/144) |  |
| The Lab release carries the web | [#146](https://github.com/omacom/omarchy-maclab/issues/146) | [#142](https://github.com/omacom/omarchy-maclab/issues/142) |  |
| Deploy can roll back to a named version and hold it there | [#148](https://github.com/omacom/omarchy-maclab/issues/148) |  |  |
| Deploy knows the web | [#147](https://github.com/omacom/omarchy-maclab/issues/147) | [#146](https://github.com/omacom/omarchy-maclab/issues/146), [#148](https://github.com/omacom/omarchy-maclab/issues/148) |  |
| Set the mini up for the web | [#173](https://github.com/omacom/omarchy-maclab/issues/173) | [#147](https://github.com/omacom/omarchy-maclab/issues/147), [#129](https://github.com/omacom/omarchy-maclab/issues/129), [#130](https://github.com/omacom/omarchy-maclab/issues/130), [#143](https://github.com/omacom/omarchy-maclab/issues/143) |  |
| The shell: top bar, sections by role, ⌘K, live state and the person's menu | [#150](https://github.com/omacom/omarchy-maclab/issues/150) | [#144](https://github.com/omacom/omarchy-maclab/issues/144), [#135](https://github.com/omacom/omarchy-maclab/issues/135), [#145](https://github.com/omacom/omarchy-maclab/issues/145) |  |
| The tunnel sends /next and the Docs address to the web | [#149](https://github.com/omacom/omarchy-maclab/issues/149) | [#173](https://github.com/omacom/omarchy-maclab/issues/173), [#150](https://github.com/omacom/omarchy-maclab/issues/150) | owner |
| Fleet: every Mac, its state, its Lease and its actions | [#151](https://github.com/omacom/omarchy-maclab/issues/151) | [#150](https://github.com/omacom/omarchy-maclab/issues/150), [#174](https://github.com/omacom/omarchy-maclab/issues/174) |  |
| Fleet: the job side panel, the live log and screen, and the charts | [#175](https://github.com/omacom/omarchy-maclab/issues/175) | [#151](https://github.com/omacom/omarchy-maclab/issues/151) |  |
| A job's page | [#152](https://github.com/omacom/omarchy-maclab/issues/152) | [#150](https://github.com/omacom/omarchy-maclab/issues/150) |  |
| Performance: public and M team views, as charts | [#153](https://github.com/omacom/omarchy-maclab/issues/153) | [#150](https://github.com/omacom/omarchy-maclab/issues/150) |  |
| Checkpoint: the owner reviews Fleet, a job and Performance at /next | [#154](https://github.com/omacom/omarchy-maclab/issues/154) | [#149](https://github.com/omacom/omarchy-maclab/issues/149), [#151](https://github.com/omacom/omarchy-maclab/issues/151), [#175](https://github.com/omacom/omarchy-maclab/issues/175), [#152](https://github.com/omacom/omarchy-maclab/issues/152), [#153](https://github.com/omacom/omarchy-maclab/issues/153) | owner |

### Phase 3: every page

| Ticket | Issue | Blocked by | |
|---|---|---|---|
| Results: the matrix heatmap, models, features, gaps, Aurora and data | [#155](https://github.com/omacom/omarchy-maclab/issues/155) | [#150](https://github.com/omacom/omarchy-maclab/issues/150) |  |
| Reports and Compares | [#156](https://github.com/omacom/omarchy-maclab/issues/156) | [#150](https://github.com/omacom/omarchy-maclab/issues/150), [#140](https://github.com/omacom/omarchy-maclab/issues/140), [#174](https://github.com/omacom/omarchy-maclab/issues/174) |  |
| Builds & Releases, candidates and the boot flow | [#157](https://github.com/omacom/omarchy-maclab/issues/157) | [#150](https://github.com/omacom/omarchy-maclab/issues/150), [#174](https://github.com/omacom/omarchy-maclab/issues/174) |  |
| People | [#158](https://github.com/omacom/omarchy-maclab/issues/158) | [#150](https://github.com/omacom/omarchy-maclab/issues/150), [#136](https://github.com/omacom/omarchy-maclab/issues/136) |  |
| My account, lending a Mac and changed terms | [#159](https://github.com/omacom/omarchy-maclab/issues/159) | [#150](https://github.com/omacom/omarchy-maclab/issues/150), [#137](https://github.com/omacom/omarchy-maclab/issues/137), [#138](https://github.com/omacom/omarchy-maclab/issues/138) |  |
| My Macs, a Volunteer's controls and macOS set-up | [#160](https://github.com/omacom/omarchy-maclab/issues/160) | [#150](https://github.com/omacom/omarchy-maclab/issues/150), [#139](https://github.com/omacom/omarchy-maclab/issues/139) |  |
| Home, Status, the terms and the Dark pages | [#161](https://github.com/omacom/omarchy-maclab/issues/161) | [#150](https://github.com/omacom/omarchy-maclab/issues/150), [#140](https://github.com/omacom/omarchy-maclab/issues/140) |  |
| lab sign-in <mac> finishes in the web | [#162](https://github.com/omacom/omarchy-maclab/issues/162) | [#150](https://github.com/omacom/omarchy-maclab/issues/150), [#132](https://github.com/omacom/omarchy-maclab/issues/132) |  |
| Phones, the keyboard and the whole web checked for every kind of viewer | [#163](https://github.com/omacom/omarchy-maclab/issues/163) | [#151](https://github.com/omacom/omarchy-maclab/issues/151), [#175](https://github.com/omacom/omarchy-maclab/issues/175), [#152](https://github.com/omacom/omarchy-maclab/issues/152), [#153](https://github.com/omacom/omarchy-maclab/issues/153), [#155](https://github.com/omacom/omarchy-maclab/issues/155), [#156](https://github.com/omacom/omarchy-maclab/issues/156), [#157](https://github.com/omacom/omarchy-maclab/issues/157), [#158](https://github.com/omacom/omarchy-maclab/issues/158), [#159](https://github.com/omacom/omarchy-maclab/issues/159), [#160](https://github.com/omacom/omarchy-maclab/issues/160), [#161](https://github.com/omacom/omarchy-maclab/issues/161), [#162](https://github.com/omacom/omarchy-maclab/issues/162) |  |

### Phase 4: the Docs address

| Ticket | Issue | Blocked by | |
|---|---|---|---|
| Docs pages: layout, rendering and search | [#164](https://github.com/omacom/omarchy-maclab/issues/164) | [#142](https://github.com/omacom/omarchy-maclab/issues/142) |  |
| The docs check and the docs-only lane in CI | [#176](https://github.com/omacom/omarchy-maclab/issues/176) | [#164](https://github.com/omacom/omarchy-maclab/issues/164) |  |
| Docs go live two minutes after merge, with no Lab release | [#165](https://github.com/omacom/omarchy-maclab/issues/165) | [#141](https://github.com/omacom/omarchy-maclab/issues/141), [#176](https://github.com/omacom/omarchy-maclab/issues/176), [#149](https://github.com/omacom/omarchy-maclab/issues/149) | owner |
| Seed the docs: about twenty pages | [#166](https://github.com/omacom/omarchy-maclab/issues/166) | [#164](https://github.com/omacom/omarchy-maclab/issues/164), [#176](https://github.com/omacom/omarchy-maclab/issues/176) |  |

### Phase 5: side by side, then the switch

| Ticket | Issue | Blocked by | |
|---|---|---|---|
| The gates speak to the web | [#167](https://github.com/omacom/omarchy-maclab/issues/167) | [#126](https://github.com/omacom/omarchy-maclab/issues/126), [#131](https://github.com/omacom/omarchy-maclab/issues/131), [#133](https://github.com/omacom/omarchy-maclab/issues/133), [#136](https://github.com/omacom/omarchy-maclab/issues/136), [#137](https://github.com/omacom/omarchy-maclab/issues/137), [#138](https://github.com/omacom/omarchy-maclab/issues/138), [#139](https://github.com/omacom/omarchy-maclab/issues/139), [#140](https://github.com/omacom/omarchy-maclab/issues/140), [#174](https://github.com/omacom/omarchy-maclab/issues/174), [#144](https://github.com/omacom/omarchy-maclab/issues/144) |  |
| The side-by-side week at /next | [#168](https://github.com/omacom/omarchy-maclab/issues/168) | [#154](https://github.com/omacom/omarchy-maclab/issues/154), [#163](https://github.com/omacom/omarchy-maclab/issues/163), [#165](https://github.com/omacom/omarchy-maclab/issues/165), [#166](https://github.com/omacom/omarchy-maclab/issues/166), [#167](https://github.com/omacom/omarchy-maclab/issues/167) | owner |
| Turn the edge's page cache off | [#169](https://github.com/omacom/omarchy-maclab/issues/169) | [#168](https://github.com/omacom/omarchy-maclab/issues/168) | owner |
| The switch | [#170](https://github.com/omacom/omarchy-maclab/issues/170) | [#169](https://github.com/omacom/omarchy-maclab/issues/169), [#148](https://github.com/omacom/omarchy-maclab/issues/148) | owner |
| After the switch: the Go pages and labd's browser sign-in go | [#171](https://github.com/omacom/omarchy-maclab/issues/171) | [#170](https://github.com/omacom/omarchy-maclab/issues/170) |  |
| Remove the old callback addresses from the GitHub OAuth app | [#177](https://github.com/omacom/omarchy-maclab/issues/177) | [#171](https://github.com/omacom/omarchy-maclab/issues/171) | owner |

## Tests

- **`web/` alone:** typecheck, lint, and unit tests for formatting and chart data.
- **Report deletion without Node:** in CI and `--local`, a deletion link is opened and used with the web stopped.
- **Auth:** a Web pass is refused on the tunnel's socket, when expired, used twice, for another request, with an unknown key, or for a Blocked person. A cut ends the person's sessions and streams with the web stopped. A Blocked account gets no session; a Forgotten one's account is erased and it returns as a new person. A session row copied from the store signs nobody in. A cross-site write to the web is refused.
- **End to end:** Playwright against a labd on loopback with seeded data and `bin/fake-github` sign-in, for each kind of viewer. It covers what is shown and hidden, every write with its ask-twice step, live updates and reconnects, and the refresh for signed-out viewers. axe checks every page.
- **On the mini after each Deploy:** both addresses answer, a signed-out page renders, a docs page renders, and SSE connects. Where the Alias is provisioned (`edge.json`), it still answers 421 and 308.
- **CI:** a `web` job in `tests.yml` when `web/`, `api/`, `pnpm-workspace.yaml` or `pnpm-lock.yaml` changes; `scripts/ci-local` runs it.
- **Review:** designs and code are reviewed before merge, as for the rest of the lab.
- **Pins that move with the rules:** `internal/repotest` pins the release workflow's triggers, its macOS job's steps, its runners, "no `npm`" in the publish job, the release's file list and the three workflows; `internal/minitest` pins the tunnel's rules, the mini's daemons and its two databases. Each ticket that changes one changes its pin.

## Risks

- **Two processes instead of one.** A down web means no pages, but Macs, `lab`, MCP, exports and report deletion links keep working through labd. The dead-man switch covers it.
- **Whoever takes the web can act as anyone.** The web signs passes for any GitHub id, Admin included. So it runs as its own user, its key is readable only by that user, nothing calls into it, labd logs the session id behind every action, and Admin's acts without a Lease go to the Lab group.
- **Better Auth's inner calls.** Erasing an account and listing sessions without a browser session use calls Better Auth does not promise to keep. The version is pinned, and the cut poll deletes rows in the web's own store directly.
- **Two stores for one person.** Who a person is lives in `auth.db`, what they may do in `labd.db`, joined by the GitHub id. labd is asked at sign-in and on every call, so a change in labd wins at once.
- **Contract drift** between labd and the web. The contract test and generated types catch it in CI.
- **Node on the mini** brings a new supply chain. Node is pinned by hash, the lockfile is frozen, the release carries only the production builds and their production dependencies, and the web runs as a user that cannot read the lab's data or secrets.
- **Docs bypass the signed release.** Bounded by the HMAC, the delivery id, the `main` and ancestry checks, the bounded extraction, the sanitiser and the CSP. A wrong page can mislead, never run code.
- **All at once** risks a bad day. The week at `/next` on the real labd, the health check and a one-step rollback keep it small.
