package server

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"testing"

	"github.com/omacom/omarchy-maclab/internal/api"
)

// acceptedTermsSHA256 is the sha256 of the terms the lab's Volunteers
// accepted. Each of their Macs carries it, and a Mac that carries another
// takes no job and no Lease until its Volunteer accepts again: the text
// labd ships changes only when the terms are meant to change, and then this
// value changes with it.
const acceptedTermsSHA256 = "95acc62011fc090b81380fb1fc68c514b888ac3558e97b37d652f5b1481c71b7"

func TestTheTermsLabdShipsAreTheOnesTheLabsVolunteersAccepted(t *testing.T) {
	j := newJoinLab(t)
	code, body := j.do("GET", "/api/join/terms", j.invite("asks").Token, "")
	var got api.JoinTerms
	if err := json.Unmarshal([]byte(body), &got); err != nil || code != 200 {
		t.Fatalf("the terms a Mac is handed: %d %s", code, body)
	}
	if got.SHA256 != acceptedTermsSHA256 {
		t.Errorf("labd hands out terms with sha256 %s, want %s", got.SHA256, acceptedTermsSHA256)
	}
	if sum := sha256.Sum256([]byte(got.Text)); hex.EncodeToString(sum[:]) != acceptedTermsSHA256 {
		t.Errorf("the text labd hands out has sha256 %x, want %s:\n%q", sum, acceptedTermsSHA256, got.Text)
	}
	if code, _ := j.enroll(j.invite("joins").Token, keyA, acceptedTermsSHA256); code != 200 {
		t.Errorf("a Mac whose owner accepted those terms enrolls: %d, want 200", code)
	}
}
