package server

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"reflect"
	"regexp"
	"strings"
	"testing"
)

// A report's deletion link over labd's own listeners, as a browser reaches
// it through the tunnel. The page the link opens and the one that follows
// the deletion are labd's own, whole in one answer: nothing of internal/web
// is in them.

// deletionLab is a labd that takes reports, serving on both its listeners.
type deletionLab struct {
	t    *testing.T
	lab  *reportsLab
	on   *listening
	said *logBuf // labd's own log
}

func newDeletionLab(t *testing.T, config func(*Config)) *deletionLab {
	t.Helper()
	l := &deletionLab{t: t, lab: newReportsLab(t, config), said: &logBuf{}}
	l.lab.s.log.SetOutput(l.said)
	l.on = listenTo(t, l.lab.s)
	return l
}

// answered is the whole of one answer.
type answered struct {
	code int
	hdr  http.Header
	body string
}

// ask sends one request through the tunnel's socket, as cloudflared does
// for a browser at 203.0.113.9, and follows no redirect.
func (l *deletionLab) ask(method, target, body string, hdr ...string) answered {
	l.t.Helper()
	pub := l.lab.s.cfg.PublicURL
	req, err := http.NewRequest(method, "http://"+pub.Host+pub.Path+target, strings.NewReader(body))
	if err != nil {
		l.t.Fatal(err)
	}
	req.Header.Set("X-Forwarded-Proto", "https")
	req.Header.Set("CF-Connecting-IP", "203.0.113.9")
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	resp, err := l.on.tunnel.Transport.RoundTrip(req)
	if err != nil {
		l.t.Fatal(err)
	}
	defer resp.Body.Close()
	text, err := io.ReadAll(resp.Body)
	if err != nil {
		l.t.Fatal(err)
	}
	return answered{resp.StatusCode, resp.Header, string(text)}
}

// upload stores one of the signed reports and returns its links, as paths
// under the Lab address.
func (l *deletionLab) upload(name string) (id, token, link string) {
	l.t.Helper()
	w := l.ask("POST", "/api/v1/reports", signedGolden(l.t, name), "Content-Type", "application/json")
	var got links
	if err := json.Unmarshal([]byte(w.body), &got); err != nil || w.code != http.StatusCreated {
		l.t.Fatalf("upload: %d %s", w.code, w.body)
	}
	link, ok := strings.CutPrefix(got.DeletionURL, l.lab.s.cfg.PublicURL.String())
	if !ok {
		l.t.Fatalf("the deletion link %q is not at the Lab address", got.DeletionURL)
	}
	return got.ID, got.token(l.t), link
}

// asTheForm is what a browser sends with the form of the deletion page: the
// page sends no referrer, so the Origin of its POST is null, and
// Sec-Fetch-Site says the form was labd's own.
var asTheForm = []string{"Content-Type", "application/x-www-form-urlencoded", "Origin", "null", "Sec-Fetch-Site", "same-origin"}

func secretForm(token string) string { return url.Values{"token": {token}}.Encode() }

var reStyle = regexp.MustCompile(`(?s)<style>(.*?)</style>`)

// labdsOwnPage fails unless w is a page whole in itself: never kept, sending
// no referrer, setting no cookie, loading nothing and running nothing, its
// one style allowed by its digest, and carrying secret nowhere a browser,
// a proxy or a log would keep it.
func labdsOwnPage(t *testing.T, what string, w answered, base, secret string) {
	t.Helper()
	for name, want := range map[string]string{
		"Cache-Control":          "no-store",
		"Referrer-Policy":        "no-referrer",
		"Content-Type":           "text/html; charset=utf-8",
		"X-Content-Type-Options": "nosniff",
	} {
		if got := w.hdr.Values(name); len(got) != 1 || got[0] != want {
			t.Errorf("%s: %s %q, want %q", what, name, got, want)
		}
	}
	style := reStyle.FindAllStringSubmatch(w.body, -1)
	if len(style) != 1 {
		t.Fatalf("%s: %d style elements, want the page's one:\n%s", what, len(style), w.body)
	}
	sum := sha256.Sum256([]byte(style[0][1]))
	if got, want := w.hdr.Get("Content-Security-Policy"), "default-src 'none'; style-src 'sha256-"+base64.StdEncoding.EncodeToString(sum[:])+"'; form-action 'self'; base-uri 'none'; frame-ancestors 'none'"; got != want {
		t.Errorf("%s: Content-Security-Policy %q, want %q", what, got, want)
	}
	for _, meta := range []string{`<meta name="referrer" content="no-referrer">`, `<meta name="robots" content="noindex">`} {
		if !strings.Contains(w.body, meta) {
			t.Errorf("%s: the page lacks %s", what, meta)
		}
	}
	for _, never := range []string{"<script", "<link", "<img", "<iframe", " src=", " style=", "url(", "@import", "//", "/assets/", "site-header", "Sign in"} {
		if strings.Contains(w.body, never) {
			t.Errorf("%s: the page has %q: it loads or runs something, or is a page of internal/web:\n%s", what, never, w.body)
		}
	}
	if links := regexp.MustCompile(` href="([^"]*)"`).FindAllStringSubmatch(w.body, -1); len(links) != 2 || links[0][1] != base+"/" || links[1][1] != base+"/terms" {
		t.Errorf("%s: the page links %q, want the lab's home and its terms alone", what, links)
	}
	if !strings.Contains(w.body, `<footer><a href="`+base+`/terms">Terms</a></footer>`) {
		t.Errorf("%s: its footer does not link the terms:\n%s", what, w.body)
	}
	if strings.Contains(w.body, "token=") {
		t.Errorf("%s: the page carries a link with a secret:\n%s", what, w.body)
	}
	keepsOutOfHeaders(t, what, w, secret)
}

// keepsOutOfHeaders fails when a header of w carries secret or sets a cookie.
func keepsOutOfHeaders(t *testing.T, what string, w answered, secret string) {
	t.Helper()
	for name, values := range w.hdr {
		if strings.Contains(strings.Join(values, "\n"), secret) {
			t.Errorf("%s: the header %s carries the link's secret", what, name)
		}
	}
	if c := w.hdr.Values("Set-Cookie"); len(c) != 0 {
		t.Errorf("%s sets a cookie: %q", what, c)
	}
}

func TestADeletionLinkOpensAndDeletesByLabdsOwnPages(t *testing.T) {
	l := newDeletionLab(t, nil)
	id, token, link := l.upload("m2-max-image2")
	otherID, _, _ := l.upload("m2-max-image2-awkward-kernel")
	address := "/reports/" + id + "/deletion"
	if link != address+"?token="+token {
		t.Fatalf("the deletion link is %q", link)
	}

	page := l.ask("GET", link, "")
	if page.code != http.StatusOK {
		t.Fatalf("opening the link: %d %s", page.code, page.body)
	}
	labdsOwnPage(t, "the page the link opens", page, "", token)
	for _, want := range []string{
		"<title>Delete report · Omarchy Mac Lab</title>",
		"<h1>Delete this report?</h1>",
		"This permanently removes the Apple MacBook Pro (16-inch, M2 Max, 2023) report uploaded ",
		"It can't be undone.",
		`<form method="post" action="` + address + `">`,
		`<input type="hidden" name="token" value="` + token + `">`,
		`<button type="submit">Delete report</button>`,
	} {
		if !strings.Contains(page.body, want) {
			t.Errorf("the page the link opens lacks %q:\n%s", want, page.body)
		}
	}
	if strings.Count(page.body, token) != 1 || strings.Contains(page.body, "_method") || strings.Contains(page.body, "csrf_token") {
		t.Errorf("the page carries the link's secret outside its form's one field, or a field no signed-out visitor sends:\n%s", page.body)
	}
	if l.lab.stored() != 2 {
		t.Fatalf("opening the link deleted something: %d reports", l.lab.stored())
	}

	done := l.ask("POST", address, secretForm(token), asTheForm...)
	if done.code != http.StatusOK {
		t.Fatalf("sending the form to the deletion address: %d %s", done.code, done.body)
	}
	labdsOwnPage(t, "the page after the deletion", done, "", token)
	for _, want := range []string{"<title>Report deleted · Omarchy Mac Lab</title>", "<h1>Report deleted</h1>", "The report and its evidence have been removed."} {
		if !strings.Contains(done.body, want) {
			t.Errorf("the page after the deletion lacks %q:\n%s", want, done.body)
		}
	}
	if strings.Contains(done.body, token) || strings.Contains(done.body, "<form") {
		t.Errorf("the page after the deletion carries the secret or a form:\n%s", done.body)
	}
	if l.lab.stored() != 1 {
		t.Fatalf("%d reports after the deletion, want the other one", l.lab.stored())
	}
	for name, target := range map[string]string{"the report": "/reports/" + id, "its deletion link": link} {
		if w := l.ask("GET", target, ""); w.code != http.StatusNotFound {
			t.Errorf("%s after the deletion: %d", name, w.code)
		}
	}
	if w := l.ask("GET", "/reports/"+otherID, ""); w.code != http.StatusOK {
		t.Errorf("the other report: %d", w.code)
	}
}

// A lab in Preview holds the rehearsal copy of the old site's reports and
// says so on its public pages. A deletion link's two pages say it too, in
// the same words, and but for that line they are the open lab's.
func TestInPreviewTheDeletionPagesNameTheLiveSite(t *testing.T) {
	dir := t.TempDir()
	_, token, link := newDeletionLab(t, func(c *Config) { c.DataDir = dir }).upload("m2-max-image2")
	l := newDeletionLab(t, func(c *Config) { c.DataDir = dir; c.Preview = true })
	const banner = `<p class="preview-banner" role="status">Preview: this lab is not open yet. ` + previewBanner + "</p>\n"

	page := l.ask("GET", link, "")
	done := l.ask("POST", strings.SplitN(link, "?", 2)[0], secretForm(token), asTheForm...)
	for what, w := range map[string]answered{"the page the link opens": page, "the page after the deletion": done} {
		if w.code != http.StatusOK || strings.Count(w.body, "</header>\n"+banner+"<main>") != 1 {
			t.Errorf("in Preview, %s: %d, and it does not name the live site under its header:\n%s", what, w.code, w.body)
			continue
		}
		if got := w.hdr.Values("X-Robots-Tag"); len(got) != 1 || got[0] != "noindex" {
			t.Errorf("in Preview, %s: X-Robots-Tag %q", what, got)
		}
		w.body = strings.Replace(w.body, banner, "", 1)
		labdsOwnPage(t, "in Preview, "+what, w, "", token)
	}
	if l.lab.stored() != 0 {
		t.Errorf("%d reports left after the deletion in Preview", l.lab.stored())
	}
}

// sameAnswer reports whether two answers are one: status, body and every
// header but the time.
func sameAnswer(a, b answered) bool {
	ah, bh := a.hdr.Clone(), b.hdr.Clone()
	ah.Del("Date")
	bh.Del("Date")
	return a.code == b.code && a.body == b.body && reflect.DeepEqual(ah, bh)
}

// Whoever asks without the link's secret learns nothing, not even whether
// the report is there: a wrong secret, none, or another report's is
// answered exactly as a report nobody uploaded is.
func TestAWrongSecretIsAnsweredAsAReportThatIsNotThere(t *testing.T) {
	l := newDeletionLab(t, nil)
	id, token, _ := l.upload("m2-max-image2")
	_, other, _ := l.upload("m2-max-image2-awkward-kernel")
	here, nowhere := "/reports/"+id, "/reports/1111111111111111aaaaaaaa"
	oldWay := func(token string) string { return url.Values{"_method": {"delete"}, "token": {token}}.Encode() }

	for way, ask := range map[string]func(report, secret string) answered{
		"opening the link": func(report, secret string) answered {
			return l.ask("GET", report+"/deletion?token="+url.QueryEscape(secret), "")
		},
		"sending the form": func(report, secret string) answered {
			return l.ask("POST", report+"/deletion", secretForm(secret), asTheForm...)
		},
		"sending the form the old way": func(report, secret string) answered {
			return l.ask("POST", report, oldWay(secret), asTheForm...)
		},
	} {
		notThere := ask(nowhere, token)
		if notThere.code != http.StatusNotFound || notThere.body != "404 page not found\n" {
			t.Fatalf("%s, for a report that is not there: %d %q, want labd's plain 404", way, notThere.code, notThere.body)
		}
		keepsOutOfHeaders(t, way+", for a report that is not there", notThere, token)
		for name, secret := range map[string]string{"a wrong secret": "wrong", "no secret": "", "another report's secret": other} {
			got := ask(here, secret)
			if !sameAnswer(got, notThere) {
				t.Errorf("%s with %s: %d %q %v, and for a report that is not there %d %q %v", way, name, got.code, got.body, got.hdr, notThere.code, notThere.body, notThere.hdr)
			}
		}
		for header, want := range map[string]string{"Cache-Control": "no-store", "Referrer-Policy": "no-referrer"} {
			if got := notThere.hdr.Values(header); len(got) != 1 || got[0] != want {
				t.Errorf("%s, refused: %s %q, want %q", way, header, got, want)
			}
		}
	}
	if bare := l.ask("GET", here+"/deletion", ""); !sameAnswer(bare, l.ask("GET", nowhere+"/deletion", "")) {
		t.Errorf("the deletion address with no query: %d %q", bare.code, bare.body)
	}
	if l.lab.stored() != 2 {
		t.Fatalf("a refused request deleted something: %d reports", l.lab.stored())
	}
}

// The form is labd's own page's to send. A page of another site, of a
// neighbour of the lab's name, or one that will not say where it is, is
// refused before the secret it sends is looked at.
func TestAnotherSitesPageCannotSendTheDeletion(t *testing.T) {
	l := newDeletionLab(t, nil)
	id, token, _ := l.upload("m2-max-image2")
	address := "/reports/" + id + "/deletion"
	for name, hdr := range map[string][]string{
		"another site's page":                        {"Origin", "https://evil.example"},
		"another site's page, no Origin":             {"Sec-Fetch-Site", "cross-site"},
		"another site's page that sends no referrer": {"Origin", "null", "Sec-Fetch-Site", "cross-site"},
		"a page of a neighbour of the lab's name":    {"Origin", "https://evil.omarchy-mac.org", "Sec-Fetch-Site", "same-site"},
		"a neighbour's page that sends no referrer":  {"Origin", "null", "Sec-Fetch-Site", "same-site"},
		"the lab's name over http":                   {"Origin", "http://" + labHost},
		"a null Origin and nothing else":             {"Origin", "null"},
		"a null Origin from no page":                 {"Origin", "null", "Sec-Fetch-Site", "none"},
	} {
		for way, send := range map[string]func() answered{
			"to the deletion address": func() answered {
				return l.ask("POST", address, secretForm(token), append([]string{"Content-Type", "application/x-www-form-urlencoded"}, hdr...)...)
			},
			"the old way": func() answered {
				return l.ask("POST", "/reports/"+id, url.Values{"_method": {"delete"}, "token": {token}}.Encode(), append([]string{"Content-Type", "application/x-www-form-urlencoded"}, hdr...)...)
			},
		} {
			w := send()
			if w.code != http.StatusForbidden {
				t.Errorf("%s, %s: %d, want 403", name, way, w.code)
			}
			keepsOutOfHeaders(t, name, w, token)
			if strings.Contains(w.body, token) {
				t.Errorf("%s, %s: the refusal repeats the secret: %s", name, way, w.body)
			}
		}
	}
	if l.lab.stored() != 1 {
		t.Fatal("another site's page deleted the report")
	}
	// A browser that names the page it sends from deletes, as one that sends
	// no referrer does.
	if w := l.ask("POST", address, secretForm(token), "Content-Type", "application/x-www-form-urlencoded", "Origin", labAddress, "Sec-Fetch-Site", "same-origin"); w.code != http.StatusOK || l.lab.stored() != 0 {
		t.Errorf("labd's own page, naming itself: %d, %d reports left", w.code, l.lab.stored())
	}
}

// The secret counts in the form's body alone: in the address of the request
// that sends the form it deletes nothing.
func TestTheSecretDeletesOnlyFromTheFormsBody(t *testing.T) {
	l := newDeletionLab(t, nil)
	id, token, link := l.upload("m2-max-image2")
	address := "/reports/" + id + "/deletion"
	for name, c := range map[string]struct{ target, body string }{
		"the secret in the address, the form empty":            {link, ""},
		"the secret in the address, a wrong one in the form":   {link, secretForm("wrong")},
		"the secret in the address, the old way":               {"/reports/" + id + "?_method=delete&token=" + token, ""},
		"the secret in the address, the old way's method sent": {"/reports/" + id + "?token=" + token, "_method=delete"},
		"the secret under another name":                        {address, url.Values{"deletion_token": {token}}.Encode()},
		"the secret as the whole body":                         {address, token},
		"the secret in a body that is no form":                 {address, `{"token":"` + token + `"}`},
	} {
		if w := l.ask("POST", c.target, c.body, asTheForm...); w.code != http.StatusNotFound {
			t.Errorf("%s: %d, want 404", name, w.code)
		}
		if l.lab.stored() != 1 {
			t.Fatalf("%s deleted the report", name)
		}
	}
	for name, hdr := range map[string][]string{
		"a form sent as text":      {"Content-Type", "text/plain", "Origin", "null", "Sec-Fetch-Site", "same-origin"},
		"a form sent in parts":     {"Content-Type", "multipart/form-data; boundary=x", "Origin", "null", "Sec-Fetch-Site", "same-origin"},
		"a form of no stated kind": {"Origin", "null", "Sec-Fetch-Site", "same-origin"},
	} {
		if w := l.ask("POST", address, secretForm(token), hdr...); w.code != http.StatusNotFound || l.lab.stored() != 1 {
			t.Errorf("%s: %d, %d reports left", name, w.code, l.lab.stored())
		}
	}
	for _, method := range []string{"DELETE", "PUT", "PATCH"} {
		if w := l.ask(method, link, secretForm(token), asTheForm...); w.code != http.StatusMethodNotAllowed || l.lab.stored() != 1 {
			t.Errorf("%s to the link: %d, %d reports left", method, w.code, l.lab.stored())
		}
	}
}

// Sending the form twice, as a reload or a second click does, deletes the
// one report and nothing more.
func TestDeletingTwiceDeletesOnce(t *testing.T) {
	l := newDeletionLab(t, nil)
	id, token, link := l.upload("m2-max-image2")
	otherID, _, otherLink := l.upload("m2-max-image2-awkward-kernel")
	address := "/reports/" + id + "/deletion"
	if w := l.ask("POST", address, secretForm(token), asTheForm...); w.code != http.StatusOK {
		t.Fatalf("the first time: %d %s", w.code, w.body)
	}
	notThere := l.ask("POST", "/reports/1111111111111111aaaaaaaa/deletion", secretForm(token), asTheForm...)
	for name, again := range map[string]answered{
		"the form again":           l.ask("POST", address, secretForm(token), asTheForm...),
		"the form again and again": l.ask("POST", address, secretForm(token), asTheForm...),
	} {
		if again.code != http.StatusNotFound || !sameAnswer(again, notThere) {
			t.Errorf("%s: %d %q, want what a report that is not there gets", name, again.code, again.body)
		}
	}
	if w := l.ask("POST", "/reports/"+id, url.Values{"_method": {"delete"}, "token": {token}}.Encode(), asTheForm...); w.code != http.StatusNotFound {
		t.Errorf("the old way, after: %d", w.code)
	}
	if w := l.ask("GET", link, ""); w.code != http.StatusNotFound {
		t.Errorf("the link again: %d", w.code)
	}
	if l.lab.stored() != 1 {
		t.Fatalf("%d reports left, want the other one", l.lab.stored())
	}
	if w := l.ask("GET", "/reports/"+otherID, ""); w.code != http.StatusOK {
		t.Errorf("the other report: %d", w.code)
	}
	if w := l.ask("GET", otherLink, ""); w.code != http.StatusOK {
		t.Errorf("the other report's deletion link: %d", w.code)
	}
}

// The link's secret, opened, refused and used, is in neither the caller log
// nor labd's own log, whatever the browser says of where it came from.
func TestTheSecretSentToTheDeletionAddressIsInNoLog(t *testing.T) {
	l := newDeletionLab(t, nil)
	id, token, link := l.upload("m2-max-image2")
	address := "/reports/" + id + "/deletion"
	l.ask("GET", link, "", "Referer", labAddress+link)
	l.ask("GET", address+"?token=wrong", "")
	l.ask("POST", address, secretForm("wrong"), asTheForm...)
	l.ask("POST", link, "", asTheForm...)
	l.ask("POST", address, secretForm(token), append([]string{"Referer", labAddress + link}, asTheForm...)...)
	if l.lab.stored() != 0 {
		t.Fatal("the report was not deleted")
	}
	raw := l.lab.s.callers.rawForTest(t)
	if n := strings.Count(raw, "\n"); n != 6 {
		t.Fatalf("%d lines in the caller log, want 6:\n%s", n, raw)
	}
	for name, text := range map[string]string{"the caller log": raw, "labd's log": l.said.String()} {
		if strings.Contains(text, token) || strings.Contains(text, "token=") {
			t.Errorf("%s holds the deletion link's secret:\n%s", name, text)
		}
	}
	for _, want := range []string{
		`"method":"GET","path":"` + address + `","status":200`,
		`"method":"GET","path":"` + address + `","status":404`,
		`"method":"POST","path":"` + address + `","status":404`,
		`"method":"POST","path":"` + address + `","status":200`,
		`"addr":"203.0.113.9"`,
	} {
		if !strings.Contains(raw, want) {
			t.Errorf("the caller log lacks %s:\n%s", want, raw)
		}
	}
}

// A Hidden report is still its uploader's to delete.
func TestTheDeletionAddressDeletesAHiddenReport(t *testing.T) {
	l := newDeletionLab(t, nil)
	id, token, link := l.upload("m2-max-image2")
	l.lab.hide(id)
	if w := l.ask("GET", "/reports/"+id, ""); w.code != http.StatusNotFound {
		t.Fatalf("a hidden report's page: %d", w.code)
	}
	if w := l.ask("GET", link, ""); w.code != http.StatusOK {
		t.Fatalf("the deletion link of a hidden report: %d", w.code)
	}
	if w := l.ask("POST", "/reports/"+id+"/deletion", secretForm(token), asTheForm...); w.code != http.StatusOK || l.lab.stored() != 0 {
		t.Errorf("deleting a hidden report: %d, %d reports left", w.code, l.lab.stored())
	}
}

// Under a prefix the form and the way home stay under it.
func TestUnderAPrefixTheDeletionPageStaysUnderIt(t *testing.T) {
	l := newDeletionLab(t, func(c *Config) {
		c.PublicURL, c.Alias = &url.URL{Scheme: "https", Host: "chonkbase.net", Path: "/maclab"}, ""
	})
	id, token, link := l.upload("m2-max-image2")
	page := l.ask("GET", link, "")
	if page.code != http.StatusOK {
		t.Fatalf("opening the link: %d %s", page.code, page.body)
	}
	labdsOwnPage(t, "the page the link opens", page, "/maclab", token)
	if want := `<form method="post" action="/maclab/reports/` + id + `/deletion">`; !strings.Contains(page.body, want) {
		t.Errorf("the page lacks %q:\n%s", want, page.body)
	}
	done := l.ask("POST", "/reports/"+id+"/deletion", secretForm(token), asTheForm...)
	if done.code != http.StatusOK || l.lab.stored() != 0 {
		t.Fatalf("sending the form: %d, %d reports left", done.code, l.lab.stored())
	}
	labdsOwnPage(t, "the page after the deletion", done, "/maclab", token)
}

// A caller on the mini reaches the same pages at the loopback port.
func TestTheDeletionPagesAnswerAtTheLoopbackPortToo(t *testing.T) {
	l := newDeletionLab(t, nil)
	id, token, link := l.upload("m2-max-image2")
	at := func(method, target, body string, hdr ...string) answered {
		t.Helper()
		req, err := http.NewRequest(method, l.on.loopback+target, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		for i := 0; i+1 < len(hdr); i += 2 {
			req.Header.Set(hdr[i], hdr[i+1])
		}
		resp, err := http.DefaultTransport.RoundTrip(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		text, _ := io.ReadAll(resp.Body)
		return answered{resp.StatusCode, resp.Header, string(text)}
	}
	page := at("GET", link, "")
	if page.code != http.StatusOK {
		t.Fatalf("opening the link: %d %s", page.code, page.body)
	}
	labdsOwnPage(t, "the page the link opens", page, "", token)
	if w := at("POST", "/reports/"+id+"/deletion", secretForm(token), "Content-Type", "application/x-www-form-urlencoded", "Origin", "https://evil.example"); w.code != http.StatusForbidden {
		t.Errorf("another site's page: %d", w.code)
	}
	done := at("POST", "/reports/"+id+"/deletion", secretForm(token), asTheForm...)
	if done.code != http.StatusOK || l.lab.stored() != 0 {
		t.Fatalf("sending the form: %d, %d reports left", done.code, l.lab.stored())
	}
	labdsOwnPage(t, "the page after the deletion", done, "", token)
}

// A person signed in to labd's own pages deletes by the link as anyone
// does. Their form carries their session's token, as every write of a
// signed-in browser must, and the page is still labd's own, theirs alone.
func TestASignedInPersonsFormGoesToTheDeletionAddressToo(t *testing.T) {
	sl := newSignInLab(t, func(c *Config) { c.MachineIDKey = testMachineIDKey() })
	b := sl.browser()
	b.mustSignIn(ownerID)
	w := sl.browser().do("POST", "/api/v1/reports", signedGolden(t, "m2-max-image2"))
	var got links
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || w.Code != http.StatusCreated {
		t.Fatalf("upload: %d %s", w.Code, w.Body)
	}
	address := "/reports/" + got.ID + "/deletion"
	page := b.do("GET", pathOf(t, got.DeletionURL), "")
	body := page.Body.String()
	for _, want := range []string{
		`<form method="post" action="` + address + `">`,
		`<input type="hidden" name="token" value="` + got.token(t) + `">`,
		`<input type="hidden" name="csrf_token" value="` + b.csrf() + `">`,
	} {
		if page.Code != http.StatusOK || !strings.Contains(body, want) {
			t.Fatalf("the page of a signed-in person: %d, without %q:\n%s", page.Code, want, body)
		}
	}
	if cc := page.Header().Get("Cache-Control"); cc != "private, no-store" {
		t.Errorf("Cache-Control %q", cc)
	}
	for _, never := range []string{"<script", "/assets/", "site-header", "@owner", "Sign out"} {
		if strings.Contains(body, never) {
			t.Errorf("the page of a signed-in person has %q: it is a page of internal/web", never)
		}
	}
	send := func(values url.Values, site string) int {
		return b.do("POST", address, values.Encode(), "Content-Type", "application/x-www-form-urlencoded", "Origin", "null", "Sec-Fetch-Site", site).Code
	}
	whole := url.Values{"token": {got.token(t)}, "csrf_token": {b.csrf()}}
	if code := send(url.Values{"token": {got.token(t)}}, "same-origin"); code != http.StatusForbidden {
		t.Errorf("without the session's token: %d", code)
	}
	for _, site := range []string{"cross-site", "same-site", "none", ""} {
		if code := send(whole, site); code != http.StatusForbidden {
			t.Errorf("with the session's token, a null Origin and Sec-Fetch-Site %q: %d", site, code)
		}
	}
	if code := send(whole, "same-origin"); code != http.StatusOK {
		t.Errorf("with the session's token, as a browser sends the page's form: %d", code)
	}
	if w := b.do("GET", pathOf(t, got.ReportURL), ""); w.Code != http.StatusNotFound {
		t.Errorf("the report after the deletion: %d", w.Code)
	}
}

// The form is still taken where the deletion page sent it before, and the
// old site's did: at the report's own address, saying _method=delete. A page
// opened or saved then still deletes.
func TestAFormSentTheOldWayStillDeletes(t *testing.T) {
	l := newDeletionLab(t, nil)
	id, token, _ := l.upload("m2-max-image2")
	l.upload("m2-max-image2-awkward-kernel")
	for name, form := range map[string]url.Values{
		"the form without its method":  {"token": {token}},
		"the form with another method": {"_method": {"put"}, "token": {token}},
	} {
		if w := l.ask("POST", "/reports/"+id, form.Encode(), asTheForm...); w.code != http.StatusNotFound || l.lab.stored() != 2 {
			t.Errorf("%s: %d, %d reports left", name, w.code, l.lab.stored())
		}
	}
	done := l.ask("POST", "/reports/"+id, url.Values{"_method": {"delete"}, "token": {token}}.Encode(), asTheForm...)
	if done.code != http.StatusOK || !strings.Contains(done.body, "<h1>Report deleted</h1>") {
		t.Fatalf("the form, sent the old way: %d %s", done.code, done.body)
	}
	labdsOwnPage(t, "the page after the deletion", done, "", token)
	if l.lab.stored() != 1 {
		t.Errorf("%d reports left, want the other one", l.lab.stored())
	}
}
