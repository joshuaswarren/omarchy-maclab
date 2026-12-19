package server

// pageToday is one page route labd serves today, and what takes its place
// when the lab's web serves the pages.
type pageToday struct {
	route   string   // as it is registered
	calls   []string // the JSON routes that exist for it
	tickets []int    // the tickets that bring what they do not give yet
	note    string   // what becomes of a page that needs neither
	page    string   // the page of the web that takes its place
	// browserOnly is a page only a browser session reaches today: the JSON
	// that takes its place is called with a Web pass and never a Lab token,
	// but the routes of either, which `lab` or MCP is to call too.
	browserOnly bool
	either      []string
}

// browserOnly is a page route that has no JSON yet, so that only a browser
// session reaches what it does. The ticket named adds its JSON and writes
// the routes here; the contract's test holds them to the Web pass.
func browserOnly(route string, ticket int, calls ...string) pageToday {
	return pageToday{route: route, calls: calls, tickets: []int{ticket}, browserOnly: true}
}

// pagesToday is every page route labd serves, each with what takes its
// place: the checklist that nothing is lost when the lab's web serves the
// pages. A page route without a row here fails the contract's test.
var pagesToday = []pageToday{
	// Results, for anyone.
	{route: "GET /{$}", calls: []string{"GET /api/v1/matrix.json"}, tickets: []int{174}},
	{route: "GET /matrix", calls: []string{"GET /api/v1/matrix.json"}, tickets: []int{174}},
	{route: "GET /gaps", tickets: []int{174}},
	{route: "GET /features", tickets: []int{174}},
	{route: "GET /features/{id}", tickets: []int{174}},
	{route: "GET /models", tickets: []int{174}},
	{route: "GET /models/{board}", tickets: []int{174}},
	{route: "GET /aurora", calls: []string{"GET /api/v1/aurora.json"}},
	{route: "GET /candidates", tickets: []int{174}},
	{route: "GET /candidates/{set}", tickets: []int{174}},
	{route: "GET /performance", calls: []string{"GET /api/v1/performance.json"}, tickets: []int{174}},
	{route: "GET /performance/{board}/{cores}", calls: []string{"GET /api/v1/performance.json"}, tickets: []int{174}},
	{route: "GET /benchmarks", note: "It moved to /performance: the web sends its visitors on."},
	{route: "GET /data", tickets: []int{174}},
	{route: "GET /status", tickets: []int{140}},

	// Reports.
	{route: "GET /reports", calls: []string{"GET /api/v1/reports.json"}, tickets: []int{140}},
	{route: "GET /reports/{id}", tickets: []int{140}},
	{route: "GET /reports/{id}/deletion", note: "labd keeps it: the one browser page it still serves."},
	{route: "POST /reports/{id}", note: "labd keeps it, with the deletion page."},
	browserOnly("POST /reports/{id}/hide", 140),
	browserOnly("POST /reports/{id}/show", 140),
	browserOnly("POST /reports/{id}/delete", 140),

	// Signing in.
	{route: "GET /sign-in", tickets: []int{144}, note: "Sign-in is the web's own."},
	{route: "GET /auth/github/callback", tickets: []int{144}, note: "Sign-in is the web's own."},
	{route: "POST /sign-out", tickets: []int{144}, note: "Sign-in is the web's own."},
	browserOnly("GET /sign-in/mac/{id}", 132),

	// A person's own account. Who the person is to the lab (ticket 135) is
	// for `lab` and MCP too; the rest is the person's alone.
	{route: "GET /me", tickets: []int{135, 137}, browserOnly: true, either: []string{"GET /api/me"}},
	browserOnly("POST /me/tokens", 137),
	browserOnly("POST /me/tokens/{token}/renew", 137),
	browserOnly("POST /me/tokens/{token}/revoke", 137),
	browserOnly("POST /me/macs/{signin}/sign-out", 137),
	browserOnly("POST /me/sign-out-everywhere", 137),
	browserOnly("POST /me/end-all-access", 137),
	browserOnly("POST /me/forget", 137),

	// Lending a Mac, and the terms.
	{route: "GET /terms", tickets: []int{138}},
	{route: "GET /lend", tickets: []int{138}},
	browserOnly("POST /lend/request", 138),
	browserOnly("POST /lend/request/withdraw", 138),
	browserOnly("GET /lend/confirm", 138),
	browserOnly("POST /lend/confirm", 138),
	browserOnly("POST /lend/confirm/approve", 138),
	browserOnly("POST /lend/confirm/cancel", 138),
	browserOnly("POST /my-macs/accept-terms", 138),

	// A Volunteer's own Mac.
	{route: "GET /my-macs", calls: []string{"GET /api/devices"}, tickets: []int{139}},
	{route: "GET /my-macs/{name}", calls: []string{"GET /api/devices/{name}", "GET /api/devices/{name}/audit", "GET /api/devices/{name}/execs", "GET /api/devices/{name}/macos", "GET /api/devices/{name}/macos-runs", "GET /api/jobs"}, tickets: []int{139}},
	{route: "POST /my-macs/{name}/window", calls: []string{"POST /api/devices/{name}/window"}, tickets: []int{139}},
	browserOnly("POST /my-macs/{name}/pause", 139),
	browserOnly("POST /my-macs/{name}/resume", 139),
	browserOnly("POST /my-macs/{name}/limit", 139),
	browserOnly("POST /my-macs/{name}/remove-limit", 139),
	browserOnly("POST /my-macs/{name}/leave", 139),
	browserOnly("POST /my-macs/{name}/macos", 139),
	browserOnly("POST /my-macs/{name}/reports/{id}/delete", 139),
	{route: "POST /macs/{name}/macos/at-mac", calls: []string{"POST /api/devices/{name}/macos/at-mac"}},
	{route: "POST /compares/{id}/done", calls: []string{"POST /api/compares/{id}/done"}, tickets: []int{139}},

	// The fleet.
	{route: "GET /macs", calls: []string{"GET /api/devices"}, tickets: []int{140}},
	{route: "GET /macs/{name}", calls: []string{"GET /api/devices/{name}", "GET /api/devices/{name}/leases", "GET /api/devices/{name}/audit", "GET /api/devices/{name}/execs", "GET /api/devices/{name}/macos-runs", "GET /api/devices/{name}/screens", "GET /api/devices/{name}/screens/{file}", "GET /api/devices/{name}/logs", "POST /api/devices/{name}/screenshot", "GET /api/jobs", "GET /api/stream"}, tickets: []int{135, 174}},
	{route: "POST /macs/{name}/lease", calls: []string{"POST /api/devices/{name}/lease"}},
	{route: "POST /macs/{name}/renew", calls: []string{"POST /api/devices/{name}/lease"}},
	{route: "POST /macs/{name}/release", calls: []string{"DELETE /api/devices/{name}/lease"}},
	{route: "POST /macs/{name}/hard-reset", calls: []string{"POST /api/devices/{name}/reset"}},
	{route: "POST /macs/{name}/handle", calls: []string{"PATCH /api/devices/{name}"}, tickets: []int{174}},
	{route: "POST /macs/{name}/counted", calls: []string{"POST /api/devices/{name}/counted"}, tickets: []int{174}},
	{route: "POST /macs/{name}/window", calls: []string{"POST /api/devices/{name}/window"}, tickets: []int{174}},
	{route: "GET /boot", calls: []string{"GET /api/devices"}, tickets: []int{174}},
	{route: "POST /boot", calls: []string{"POST /api/jobs"}},

	// Jobs and Compares.
	{route: "GET /jobs", calls: []string{"GET /api/jobs"}},
	{route: "GET /jobs/{id}", calls: []string{"GET /api/jobs/{id}", "GET /api/jobs/{id}/files/{name...}"}},
	{route: "POST /jobs/{id}/cancel", calls: []string{"POST /api/jobs/{id}/cancel"}},
	{route: "POST /jobs/{id}/retry", calls: []string{"POST /api/jobs/{id}/retry"}},
	{route: "POST /jobs/{id}/publish", calls: []string{"POST /api/jobs/{id}/publish"}, tickets: []int{174}},
	{route: "GET /compares", calls: []string{"GET /api/jobs"}, tickets: []int{174}},
	{route: "GET /compares/{id}", calls: []string{"GET /api/jobs/{id}"}, tickets: []int{174}},
	{route: "POST /compares/{id}/publish", calls: []string{"POST /api/compares/{id}/publish"}, tickets: []int{174}},

	// Builds and Releases.
	{route: "GET /builds", calls: []string{"GET /api/builds"}, tickets: []int{174}},
	{route: "GET /builds/{id}", calls: []string{"GET /api/builds/{id}", "GET /api/builds/{id}/log", "GET /api/builds/{id}/files/{name}"}, tickets: []int{174}},
	{route: "POST /builds/{id}/cancel", calls: []string{"POST /api/builds/{id}/cancel"}, tickets: []int{174}},
	{route: "GET /builds/sets", calls: []string{"GET /api/sets"}, tickets: []int{174}},
	{route: "GET /builds/sets/{name}", calls: []string{"GET /api/sets/{name}"}, tickets: []int{174}},
	{route: "GET /releases", calls: []string{"GET /api/installed"}, tickets: []int{174}},
	{route: "POST /releases/{release}/verdict", calls: []string{"POST /api/installed/{release}/verdict"}, tickets: []int{174}},
	{route: "POST /releases/{release}/macs/{mac}/promote", calls: []string{"POST /api/installed/{release}/promote"}, tickets: []int{174}},

	// People and roles.
	browserOnly("GET /people", 136),
	browserOnly("POST /people/mark", 136),
	browserOnly("POST /people/{id}/m-team", 136),
	browserOnly("POST /people/{id}/m-team/remove", 136),
	browserOnly("POST /people/{id}/maintainer", 136),
	browserOnly("POST /people/{id}/maintainer/remove", 136),
	browserOnly("POST /people/{id}/request/approve", 136),
	browserOnly("POST /people/{id}/request/decline", 136),
	browserOnly("POST /people/{id}/cap", 136),
	browserOnly("POST /people/{id}/block", 136),
	browserOnly("POST /people/{id}/unblock", 136),
	browserOnly("POST /people/{id}/forget", 136),
	browserOnly("POST /people/{account}/end-all-access", 136),
	browserOnly("POST /people/{account}/tokens/{token}/revoke", 136),
	browserOnly("POST /people/{id}/macs/{signin}/sign-out", 136),
	{route: "POST /people/{id}/leases/{mac}/end", calls: []string{"DELETE /api/devices/{name}/lease"}, tickets: []int{136}},
	{route: "POST /people/{id}/enrollments/{mac}/end", calls: []string{"POST /api/devices/{name}/end-enrollment"}, tickets: []int{136}},
}
