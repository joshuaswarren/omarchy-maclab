// Package linkpages is the two pages of a report's deletion link: the
// question the link opens, and what follows the deletion. They are labd's
// own and whole in one answer: no script, no file of any address, nothing of
// the lab's other pages but a link home and one to the terms, so the link
// works whatever serves those.
package linkpages

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"html/template"
	"net/http"
)

// style is the pages' one style: the colours, type and spacing of the lab's
// design (docs/design/DESIGN.md), with the fonts the system has. It holds no
// comment, which the template would take out, and its digest is the one the
// pages allow.
const style = `
html{color-scheme:dark}
body{margin:0;background:#09090B;color:#D4D4D8;font:400 14px/24px Geist,ui-sans-serif,system-ui,sans-serif}
header{display:flex;align-items:center;height:56px;padding:0 24px;border-bottom:1px solid rgb(255 255 255/8%)}
header a{color:#EDEEF1;font-size:16px;font-weight:500;text-decoration:none}
.preview-banner{padding:8px 24px;background:#231E16;border-bottom:1px solid rgb(242 187 104/24%);font-size:13px;line-height:20px}
.preview-banner a{color:#78BEFF;text-underline-offset:2px}
main{box-sizing:border-box;width:min(480px,100% - 48px);margin:32px auto 16px;padding:20px;background:#111214;border:1px solid rgb(255 255 255/8%);border-radius:6px}
h1{margin:0 0 12px;color:#EDEEF1;font-size:22px;line-height:30px;font-weight:500;letter-spacing:-.02em}
p{margin:0}
form{margin:20px 0 0}
button{height:32px;padding:0 12px;border:0;border-radius:6px;background:#FF7885;color:#09090B;font:500 14px/20px Geist,ui-sans-serif,system-ui,sans-serif;cursor:pointer}
footer{width:min(480px,100% - 48px);margin:0 auto 32px;font-size:13px;line-height:20px}
footer a{color:#B6BBC5}
a:focus-visible,button:focus-visible{outline:2px solid rgb(202 255 4/80%);outline-offset:2px}
`

// csp lets a page load nothing and run nothing: its style is allowed by its
// digest, and its form is sent to labd alone.
var csp = func() string {
	sum := sha256.Sum256([]byte(style))
	return "default-src 'none'; style-src 'sha256-" + base64.StdEncoding.EncodeToString(sum[:]) + "'; form-action 'self'; base-uri 'none'; frame-ancestors 'none'"
}()

func page(title, main string) *template.Template {
	return template.Must(template.New(title).Parse(`<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8">
<title>` + title + ` · Omarchy Mac Lab</title>
<meta name="viewport" content="width=device-width,initial-scale=1">
<meta name="referrer" content="no-referrer">
<meta name="robots" content="noindex">
<style>` + style + `</style>
</head>
<body>
<header><a href="{{.Home}}">Omarchy Mac Lab</a></header>
{{if .LiveSite}}<p class="preview-banner" role="status">Preview: this lab is not open yet. The live site is <a href="https://{{.LiveSite}}">{{.LiveSite}}</a>.</p>
{{end}}<main>
` + main + `</main>
<footer><a href="{{.Terms}}">Terms</a></footer>
</body>
</html>
`))
}

var (
	ask = page("Delete report", `<h1>Delete this report?</h1>
<p>This permanently removes the {{.Model}} report uploaded {{.Uploaded}}, with all its evidence. It can't be undone.</p>
<form method="post" action="{{.Action}}">
<input type="hidden" name="token" value="{{.Token}}">
{{if .CSRF}}<input type="hidden" name="csrf_token" value="{{.CSRF}}">
{{end}}<button type="submit">Delete report</button>
</form>
`)
	deleted = page("Report deleted", `<h1>Report deleted</h1>
<p>The report and its evidence have been removed.</p>
`)
)

// Lab is where a page's links lead: the lab's home, from the name in the
// header, and its terms, from the footer, as on every page of the lab.
// LiveSite is set by a lab in Preview alone: the page then says so and names
// that site as the live one, as the lab's public pages do.
type Lab struct{ Home, Terms, LiveSite string }

// Deletion is the report a deletion link names, and the form that deletes it.
type Deletion struct {
	Lab
	// Action is the deletion address, without its query: the form is sent
	// there with the link's secret in its body, and nowhere else.
	Action string
	// Model and Uploaded say which report it is.
	Model, Uploaded string
	// Token is the link's secret.
	Token string
	// CSRF is the token of the viewer's browser session with labd, which a
	// signed-in browser's form must carry; "" signed out.
	CSRF string
}

// Ask writes the question a deletion link opens.
func Ask(w http.ResponseWriter, d Deletion) error { return write(w, ask, d) }

// Deleted writes what follows the deletion.
func Deleted(w http.ResponseWriter, lab Lab) error { return write(w, deleted, lab) }

// write answers with a page that is never kept and names no page it came
// from: the one it answers may carry the link's secret in its address.
func write(w http.ResponseWriter, page *template.Template, data any) error {
	var buf bytes.Buffer
	if err := page.Execute(&buf, data); err != nil {
		return err
	}
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Content-Security-Policy", csp)
	h.Set("Cache-Control", "no-store")
	h.Set("Referrer-Policy", "no-referrer")
	_, err := w.Write(buf.Bytes())
	return err
}
