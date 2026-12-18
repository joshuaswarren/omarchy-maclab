package agent

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRunABProvisionRecordsErrorWhenOmarchyProvisionUserFails(t *testing.T) {
	root := t.TempDir()
	specPath := filepath.Join(root, "run.json")
	specBytes, err := json.Marshal(ABRunSpec{RunID: "ab-prov-fail"})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(specPath, specBytes, 0o644); err != nil {
		t.Fatal(err)
	}

	omarchyPath := filepath.Join(root, "omarchy")
	provBin := filepath.Join(omarchyPath, "bin/omarchy-provision-user")
	if err := os.MkdirAll(filepath.Dir(provBin), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(provBin, []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	logDir := filepath.Join(root, "log")
	statusPath := filepath.Join(root, "state/provision-status.json")
	sudoersDir := filepath.Join(root, "sudoers.d")

	autologinCalled := false
	deps := abProvisionDeps{
		logDir:      logDir,
		statusPath:  statusPath,
		omarchyPath: omarchyPath,
		groupsFile:  filepath.Join(root, "missing-groups"),
		sudoersDir:  sudoersDir,
		runCmd: func(ctx context.Context, stdin, name string, args ...string) ([]byte, error) {
			if name == "runuser" && strings.Contains(strings.Join(args, " "), provBin) {
				return []byte("setup step failed: missing hyprland config\n"), errors.New("exit status 1")
			}
			return nil, nil
		},
		autologin: func(username string, say func(string, ...any)) error {
			autologinCalled = true
			return nil
		},
	}

	if err := runABProvision(context.Background(), specPath, deps); err != nil {
		t.Fatalf("runABProvision returned unexpected error: %v", err)
	}

	raw, err := os.ReadFile(statusPath)
	if err != nil {
		t.Fatalf("read provision-status.json: %v", err)
	}
	var st abProvisionStatus
	if err := json.Unmarshal(raw, &st); err != nil {
		t.Fatalf("unmarshal provision-status.json: %v", err)
	}
	if st.OK {
		t.Fatalf("provision-status.json recorded OK=true after omarchy-provision-user failed: %+v", st)
	}
	if !strings.Contains(st.Error, "omarchy-provision-user") || !strings.Contains(st.Error, "missing hyprland config") {
		t.Fatalf("provision-status.json error = %q, want omarchy-provision-user failure detail", st.Error)
	}
	if autologinCalled {
		t.Fatalf("autologin was configured despite failed omarchy-provision-user")
	}
}

func TestRunABProvisionSucceedsWhenOmarchyProvisionUserSucceeds(t *testing.T) {
	root := t.TempDir()
	specPath := filepath.Join(root, "run.json")
	specBytes, err := json.Marshal(ABRunSpec{RunID: "ab-prov-ok"})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(specPath, specBytes, 0o644); err != nil {
		t.Fatal(err)
	}

	omarchyPath := filepath.Join(root, "omarchy")
	provBin := filepath.Join(omarchyPath, "bin/omarchy-provision-user")
	if err := os.MkdirAll(filepath.Dir(provBin), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(provBin, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	logDir := filepath.Join(root, "log")
	statusPath := filepath.Join(root, "state/provision-status.json")
	sudoersDir := filepath.Join(root, "sudoers.d")

	autologinCalled := false
	provCalled := false
	deps := abProvisionDeps{
		logDir:      logDir,
		statusPath:  statusPath,
		omarchyPath: omarchyPath,
		groupsFile:  filepath.Join(root, "missing-groups"),
		sudoersDir:  sudoersDir,
		runCmd: func(ctx context.Context, stdin, name string, args ...string) ([]byte, error) {
			if name == "runuser" && strings.Contains(strings.Join(args, " "), provBin) {
				provCalled = true
			}
			return nil, nil
		},
		autologin: func(username string, say func(string, ...any)) error {
			autologinCalled = true
			return nil
		},
	}

	if err := runABProvision(context.Background(), specPath, deps); err != nil {
		t.Fatalf("runABProvision: %v", err)
	}

	raw, err := os.ReadFile(statusPath)
	if err != nil {
		t.Fatalf("read provision-status.json: %v", err)
	}
	var st abProvisionStatus
	if err := json.Unmarshal(raw, &st); err != nil {
		t.Fatalf("unmarshal provision-status.json: %v", err)
	}
	if !st.OK || st.Error != "" {
		t.Fatalf("provision-status.json = %+v, want OK=true and empty Error", st)
	}
	if !provCalled || !autologinCalled {
		t.Fatalf("expected provCalled=%v and autologinCalled=%v to both be true", provCalled, autologinCalled)
	}
}
