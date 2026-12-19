package terms

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"
)

func TestTheTermsLabdCarriesAreTheShippedFile(t *testing.T) {
	shipped, err := os.ReadFile("terms.txt")
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(shipped)
	text := Shipped()
	if text.SHA256 != hex.EncodeToString(sum[:]) || text.Body != string(shipped) {
		t.Error("labd carries a text that is not the file")
	}
	if text.Date != "2026-11-17" {
		t.Errorf("its date is %q", text.Date)
	}
	if text.Body != Line+"\n" || text.Line != Line || Line != "This Mac is for testing: the lab may install anything on it and run any test, and its data may be lost." {
		t.Error("the terms are not the spec's")
	}
	if texts, err := filepath.Glob("*.txt"); err != nil || len(texts) != 1 {
		t.Errorf("the package holds %d texts (%v): the terms alone", len(texts), err)
	}
}
