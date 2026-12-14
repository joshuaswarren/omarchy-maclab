package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/omacom/omarchy-maclab/internal/api"
)

func TestLabImageCLIAndMCP(t *testing.T) {
	var gotSpec api.JobSpec
	var uploads int
	c := labAt(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "POST /api/artifacts":
			io.Copy(io.Discard, r.Body)
			uploads++
			io.WriteString(w, `{"sha256":"`+strings.Repeat("cd", 32)+`"}`)
		case "POST /api/jobs":
			if err := json.NewDecoder(r.Body).Decode(&gotSpec); err != nil {
				http.Error(w, err.Error(), 400)
				return
			}
			json.NewEncoder(w).Encode(api.Job{ID: "j-img-1", State: api.JobQueued, Spec: gotSpec})
		default:
			http.Error(w, "unexpected "+r.Method+" "+r.URL.Path, http.StatusBadRequest)
		}
	})

	// 1. CLI `lab image` with --channel + --gui-test + --allow-no-oob + --no-wait.
	err := runImageCommand(context.Background(), c, []string{
		"m5-air",
		"--channel", "edge",
		"--gui-test", "gui-smoke",
		"--allow-no-oob",
		"--force-stub",
		"--no-wait",
	})
	if err != nil {
		t.Fatalf("runImageCommand: %v", err)
	}
	if gotSpec.Device != "m5-air" || gotSpec.Image == nil || gotSpec.Image.Source.Channel != "edge" || !gotSpec.Image.AllowNoOOB || !gotSpec.Image.ForceStub {
		t.Fatalf("unexpected CLI JobSpec: %+v", gotSpec)
	}
	if len(gotSpec.Tests) != 1 || gotSpec.Tests[0].Builtin != "gui-smoke" || !gotSpec.Tests[0].GUI {
		t.Fatalf("unexpected CLI tests: %+v", gotSpec.Tests)
	}

	// 2. MCP `lab_image` with local image upload.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	st, ct := mcp.NewInMemoryTransports()
	if _, err := newMCP(c).Connect(ctx, st, nil); err != nil {
		t.Fatal(err)
	}
	session, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "0"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()

	zipFile := filepath.Join(t.TempDir(), "edge.zip")
	_ = os.WriteFile(zipFile, []byte("fake-zip"), 0o644)
	res, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "lab_image",
		Arguments: map[string]any{
			"device":       "m5-air",
			"image_path":   zipFile,
			"lane":         "edge",
			"gui_tests":    []string{"gui-smoke"},
			"allow_no_oob": true,
		},
	})
	if err != nil {
		t.Fatalf("CallTool lab_image: %v", err)
	}
	if res.IsError || uploads != 1 || gotSpec.Image == nil || gotSpec.Image.Source.Artifact != strings.Repeat("cd", 32) {
		t.Fatalf("unexpected MCP result: isError=%v uploads=%d spec=%+v", res.IsError, uploads, gotSpec)
	}
}
