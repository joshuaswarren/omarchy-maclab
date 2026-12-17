package client

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/omacom/omarchy-maclab/internal/api"
)

func TestSubmitRefusesOldControllerDroppingImageSpec(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/jobs" && r.Method == http.MethodPost {
			// Simulate an older controller that ignores unknown "image" JSON field.
			_ = json.NewEncoder(w).Encode(api.Job{
				ID:   "j-old",
				Spec: api.JobSpec{Device: "m5"},
			})
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	c := &Client{URL: srv.URL, Token: "test", http: srv.Client()}
	_, err := c.Submit(context.Background(), api.JobSpec{
		Device: "m5",
		Image: &api.ImageJobSpec{
			Source: api.ImageSource{Channel: "edge"},
		},
	})
	if err == nil || !strings.Contains(err.Error(), "omitted image request identity") {
		t.Fatalf("expected upgrade error when controller drops Image spec, got %v", err)
	}
}
