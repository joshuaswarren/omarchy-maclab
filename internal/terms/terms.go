// Package terms is the Volunteer's terms: terms.txt, compiled into labd and
// shipped beside it in a Lab release. labd hands the text to a Mac that
// joins and shows it to whoever lends one. Its version is its date and the
// sha256 of the file; the terms are one line, dated by date.
package terms

import (
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"regexp"
	"strings"
)

//go:embed terms.txt
var text string

// Text is a text, as shipped.
type Text struct {
	Body   string
	Line   string // the terms' one line, without its newline
	Date   string // 2026-11-14
	SHA256 string
}

var reTextDate = regexp.MustCompile(`\b\d{4}-\d{2}-\d{2}\b`)

func textOf(body string) Text {
	sum := sha256.Sum256([]byte(body))
	t := Text{Body: body, SHA256: hex.EncodeToString(sum[:])}
	if lines := strings.SplitN(body, "\n", 3); len(lines) > 1 {
		t.Date = reTextDate.FindString(lines[1])
	}
	return t
}

// date is the date of terms.txt: change both together.
const date = "2026-11-17"

// Line is the Volunteer's terms, the one line of terms.txt.
var Line = strings.TrimRight(text, "\n")

// Shipped are the Volunteer's terms.
func Shipped() Text {
	t := textOf(text)
	t.Date, t.Line = date, Line
	return t
}
