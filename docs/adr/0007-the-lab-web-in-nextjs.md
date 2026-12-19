---
status: accepted
---

# The lab's web is a Next.js app beside labd

The lab's pages are Go templates with a little vanilla JS (`internal/web/`), ported screen by screen from the Rails site. They work, but they are hard to move forward, and the owner wants a modern interface: live everywhere, charts for performance, a command palette, one design system. The spec (section 2) forbids a Node build chain, and section 5 asks that signed-out pages run no script and be cached at the edge.

We decided:

- **The web is a Next.js app (App Router, React 19, TypeScript, Tailwind v4, shadcn/ui) in `web/`.** It renders every page of the Lab address and of the Docs address, `docs.omarchy-mac.org`. It runs on the mini under launchd, on a Node pinned and shipped inside the Lab release.
- **labd becomes headless.** It keeps devices, Leases, the job queue, the recovery ladder, Out-of-band control, notifications, stores, people and roles, Lab tokens, the live stream, Mac and Builder endpoints and exports. `internal/web/`, the page handlers and labd's browser sign-in go.
- **Better Auth says who a person is; labd says what they may do.**
  - Better Auth runs in the web: GitHub sign-in for identity only, and the browser's session. It keeps the GitHub id and handle, and no e-mail address, GitHub token, browser name or address.
  - The browser talks only to the web. For a signed-in person the web sends labd a Web pass with each call: an Ed25519 JWT it signs with its own key, good for under a minute and for one use, naming the person's GitHub id, their session and the one request it is for. labd accepts it only on the web's socket.
  - labd maps the GitHub id to a Person and applies roles, Leases and ADR 0008 as for any caller. The web holds no rule of who may see or do what.
  - The web tells labd of a sign-in before it makes a session; labd makes or updates the person and refuses a Blocked account.
  - labd judges whether a session still counts without keeping sessions: per person it keeps the time before which none does, set by Block, End all access, "Sign out everywhere" and Forgotten. The web asks labd for these cuts and deletes the sessions. Nothing calls into the web.
  - `lab`, MCP, Macs and the Builder keep their own credentials against labd's `/api/*`. labd keeps GitHub for what is not the browser's sign-in: looking handles up and checking a Mac's sign-in.
- **One tunnel, two origins behind it.** `cloudflared` routes by hostname and path. `/api/*`, `/join`, `/install`, `/install/*`, `/healthz` and the report-deletion address go to labd's socket; every other path of both addresses, sign-in included, goes to the web's socket. Macs, the Builder, `lab` and MCP never pass through Node. The Docs address is the only address added; ADR 0005's one tunnel stands, and the lab's sign-in is still the only gate.
- **The report-deletion link is the one browser page labd keeps.** Its token is the credential and labd's own origin check guards its form, with no session involved, so deleting a report never depends on the web.
- **The API has a contract.** `api/openapi.yaml` describes every route the web calls; the TypeScript types are generated from it, and a Go test fails when a handler and the file disagree.
- **Pages may run script and are not cached at the edge.** The spec's "no script on signed-out pages" rule and the 60 s page cache go; fingerprinted assets stay cached for a year. No search engine needs the lab.
- **Docs are HTML in this repository with their own fast lane.** Pages live under `docs/site/` as HTML article bodies. A pull request that touches only `docs/site/` runs only the docs checks. On merge, GitHub's signed webhook makes labd fetch that commit's `docs/site/` from GitHub and swap it in, with no Lab release. The web sanitises every page on render.
- **Dark only.** The design is `docs/design/DESIGN.md`.

## Considered options

- **A React app built to static files and embedded in labd.** Keeps the mini Node-free, but every page becomes client-rendered, sign-in and form posts need more glue, and the owner preferred a full framework.
- **Astro with React islands.** Suits content sites; the console is an app with about 60 actions and live streams, so nearly every page would be one large island.
- **A CMS for docs (Payload with Fumadocs, Outline, Wiki.js).** Payload matched the look and gave in-browser drafts, but adds a database and an admin surface on a public host. The owner chose plain HTML in git.
- **Docs through the Lab release.** About 35 minutes from merge to live (CI, release, the 5-minute Deploy poll). Too slow for a knowledge base.
- **labd keeps the browser sign-in and Next.js forwards its cookie.** One credential system, but the owner wanted a modern auth framework in the web, and a browser that talks only to the web is a smaller surface for labd.
- **Better Auth owning roles too** (its admin plugin). Rejected: Macs, `lab`, MCP and the Builder would still need labd's rules, so roles would live in two places.
- **Rewriting labd in TypeScript.** The controller is what keeps Macs safe and is modelled in TLA+; the pain was the interface, not the controller.

## Consequences

- AGENTS.md's "No Docker, Kubernetes or Node build chain" and the spec (sections 2, 5, 6 and 11) change to allow Node in `web/` and the pinned Node on the mini, before any Node code lands. `scripts/mini/` still needs only what macOS has: Node comes in the Lab release, not from Homebrew.
- The parity test against Rails (`page_parity_test.go`), `scripts/parity-gate` and `site/` go with the Rails retirement that comes first.
- The web is a second process to watch: the dead-man switch, `scripts/mini/check` and the post-Deploy smoke test cover it. When it is down, labd's API, Macs and `lab` keep working.
- Whoever controls the web can sign a Web pass for anyone, Admin included. The web runs as its own user with its key readable only by it, nothing calls into it, and labd logs the session behind every act.
- Better Auth keeps a session's token in its store unhashed, where labd kept only a hash. The cookie carries the token signed with a secret the store does not hold, so a row copied from the store signs nobody in, and the bearer plugin stays off. The store is not backed up: it holds nothing a sign-in does not make again.
- `lab sign-in <mac>`'s browser step becomes an approval by a signed-in person, where it was a GitHub round trip of labd's own that made no session.
- A write from a browser is checked by origin in the web; labd's CSRF token goes with its browser session.
- Who a person is lives in the web's `auth.db`, what they may do in `labd.db`, joined by the GitHub id.
- labd names each listener instead of treating every Unix connection as the tunnel. The web reaches labd on its own socket, where labd takes only the web's one forwarded-address header. The web runs as its own user and cannot read the lab's data or secrets.
- The roles and the terms text leave `internal/web` before it goes; the terms keep their bytes and digest, which Volunteers' jobs and Leases depend on.
- Docs content reaches the mini without a signed Lab release. The webhook's HMAC, a check that the commit is on `main`, and the sanitiser bound what a bad page can do: it can say something wrong, never run code.
