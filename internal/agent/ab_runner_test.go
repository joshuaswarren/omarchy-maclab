package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/omacom/omarchy-maclab/internal/api"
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

func TestRunABTestsEnforcesRequireWatchdog(t *testing.T) {
	t.Run("refuses RequireWatchdog test when watchdog marker is absent", func(t *testing.T) {
		root := t.TempDir()
		called := false
		results := runABTestSpecs(context.Background(), &ABRunSpec{
			RunID: "ab-wd-missing",
			Tests: []api.TestSpec{
				{Name: "dangerous", Builtin: "boot-health", RequireWatchdog: true},
				{Name: "safe", Builtin: "boot-health", RequireWatchdog: false},
			},
		}, abTestRunDeps{
			logDir:       filepath.Join(root, "log"),
			watchdogMark: filepath.Join(root, "watchdog-ready"),
			watchdogWait: 20 * time.Millisecond,
			runTest: func(ctx context.Context, runID string, ts api.TestSpec, outDir string) api.TestResult {
				if ts.Name == "dangerous" {
					called = true
				}
				return api.TestResult{Name: ts.Name, Passed: true}
			},
		})
		if called {
			t.Fatal("RequireWatchdog test executed even though Slot B watchdog was not held")
		}
		if len(results) != 2 {
			t.Fatalf("got %d results, want 2", len(results))
		}
		if results[0].Passed || !strings.Contains(results[0].Error, "agent-held watchdog required") {
			t.Fatalf("dangerous test result = %+v, want Passed=false with watchdog required error", results[0])
		}
		if !results[1].Passed {
			t.Fatalf("non-watchdog test should still pass, got %+v", results[1])
		}
	})

	t.Run("RunABDeadline marks watchdog ready while held and allows RequireWatchdog test", func(t *testing.T) {
		root := t.TempDir()
		specPath := filepath.Join(root, "run.json")
		specBytes, _ := json.Marshal(ABRunSpec{RunID: "ab-wd-ok", RunDeadlineSec: 30})
		if err := os.WriteFile(specPath, specBytes, 0o644); err != nil {
			t.Fatal(err)
		}
		markPath := filepath.Join(root, "watchdog-ready")

		ctx, cancel := context.WithCancel(context.Background())
		doneCh := make(chan error, 1)
		go func() {
			doneCh <- runABDeadline(ctx, specPath, abDeadlineDeps{
				openWatchdog: func() (io.Writer, error) { return &bytes.Buffer{}, nil },
				pingInit:     func(context.Context) error { return nil },
				logDir:       filepath.Join(root, "log"),
				watchdogMark: markPath,
			})
		}()

		results := runABTestSpecs(context.Background(), &ABRunSpec{
			RunID: "ab-wd-ok",
			Tests: []api.TestSpec{{Name: "wd-test", Builtin: "boot-health", RequireWatchdog: true}},
		}, abTestRunDeps{
			logDir:       filepath.Join(root, "log"),
			watchdogMark: markPath,
			watchdogWait: 2 * time.Second,
			runTest: func(ctx context.Context, runID string, ts api.TestSpec, outDir string) api.TestResult {
				return api.TestResult{Name: ts.Name, Passed: true}
			},
		})
		if len(results) != 1 || !results[0].Passed {
			cancel()
			<-doneCh
			t.Fatalf("expected RequireWatchdog test to pass once deadline holds watchdog, got %+v", results)
		}
		if !slotBWatchdogHeld(markPath) {
			cancel()
			<-doneCh
			t.Fatalf("expected watchdog marker %s to be held while RunABDeadline is running", markPath)
		}
		cancel()
		<-doneCh
		// Give the watchdog goroutine a moment to clean up its marker.
		deadline := time.Now().Add(time.Second)
		for time.Now().Before(deadline) {
			if _, err := os.Stat(markPath); os.IsNotExist(err) {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("watchdog marker %s was not removed after RunABDeadline exited", markPath)
	})
}

func TestRunABDeadlineForcesRebootAndWritesDeadlineTxt(t *testing.T) {
	root := t.TempDir()
	specPath := filepath.Join(root, "run.json")
	specBytes, _ := json.Marshal(ABRunSpec{RunID: "ab-deadline-hit", RunDeadlineSec: 1})
	if err := os.WriteFile(specPath, specBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	logDir := filepath.Join(root, "log")
	rebooted := false
	err := runABDeadline(context.Background(), specPath, abDeadlineDeps{
		openWatchdog: func() (io.Writer, error) { return nil, errors.New("no watchdog") },
		pingInit:     func(context.Context) error { return nil },
		logDir:       logDir,
		watchdogMark: filepath.Join(root, "watchdog-ready"),
		deadline:     25 * time.Millisecond,
		forceReboot:  func() { rebooted = true },
	})
	if err != nil {
		t.Fatalf("runABDeadline: %v", err)
	}
	if !rebooted {
		t.Fatal("forceReboot was not called when deadline expired")
	}
	b, err := os.ReadFile(filepath.Join(logDir, "deadline.txt"))
	if err != nil {
		t.Fatalf("read deadline.txt: %v", err)
	}
	if !strings.Contains(string(b), "ab-deadline-hit") {
		t.Fatalf("deadline.txt = %q, want RunID ab-deadline-hit", string(b))
	}
}
