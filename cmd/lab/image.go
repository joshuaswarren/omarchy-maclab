package main

import (
	"context"
	"flag"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/omacom/omarchy-maclab/internal/api"
	"github.com/omacom/omarchy-maclab/internal/client"
)

func runImageCommand(ctx context.Context, c *client.Client, args []string) error {
	fs := flag.NewFlagSet("image", flag.ContinueOnError)
	channel := fs.String("channel", "", "release channel: stable, rc, or edge (resolved via signed catalog)")
	imageURL := fs.String("image-url", "", "direct HTTPS URL to an os-package.zip (requires --sha256)")
	sha := fs.String("sha256", "", "pinned 64-hex SHA-256 of the image zip")
	imageFile := fs.String("image-file", "", "local os-package.zip to upload to labd CAS (or an already uploaded 64-hex sha256)")
	lane := fs.String("lane", "", "Omarchy lane for install.conf: stable, rc, or edge (defaults to --channel or edge)")
	metaURL := fs.String("metadata-url", "", "optional installer_data.json URL for stub compatibility check")
	metaSHA := fs.String("metadata-sha256", "", "optional installer_data.json 64-hex SHA-256")
	bootTimeout := fs.Int("boot-timeout", 0, "seconds to wait for Slot A to return after reboot (default 240)")
	deadline := fs.Int("deadline", 0, "hard safety ceiling in seconds before Slot B forces reboot (default 900)")
	wdOpen := fs.Int("watchdog-open-timeout", 0, "watchdog.open_timeout seconds appended to Slot B limine.conf (default 180)")
	scriptTimeout := fs.Duration("script-timeout", 0, "time each --script/--gui-script test may run (default 5m, at most 4h)")
	forceStub := fs.Bool("force-stub", false, "bypass Slot B stub supported_fw check (for bring-up hardware)")
	allowUnlisted := fs.Bool("allow-unlisted-model", false, "allow an unlisted Mac to use a signed catalog when every enabled model shares one payload digest")
	allowNoOOB := fs.Bool("allow-no-oob", false, "allow flashing an uncabled Lab-owned Mac without an oobd Sighting (pre-apple_wdt hangs need a manual power cycle)")
	copyWiFi := fs.Bool("copy-wifi", false, "copy NetworkManager Wi-Fi profiles (never labd secrets) to Slot B")
	noGUI := fs.Bool("no-gui", false, "skip disposable GUI user provisioning and desktop session wait on Slot B")
	noWait := fs.Bool("no-wait", false, "queue the job and return")
	var tests, guiTests, scripts, guiScripts, payload multi
	fs.Var(&tests, "test", "builtin test to run on Slot B (repeatable)")
	fs.Var(&guiTests, "gui-test", "builtin GUI test to run in Slot B's Wayland session (repeatable)")
	fs.Var(&scripts, "script", "shell script test to upload and run on Slot B (repeatable)")
	fs.Var(&guiScripts, "gui-script", "shell script test to upload and run in Slot B's Wayland session (repeatable)")
	fs.Var(&payload, "payload", "file for --script tests to read from $MACLAB_IN, NAME=FILE or NAME=SHA256 (repeatable)")

	pos := parse(fs, args)
	if err := need(pos, 1, "lab image <device> (--channel stable|rc|edge | --image-url URL --sha256 HEX | --image-file PATH) [flags]"); err != nil {
		return err
	}
	if *scriptTimeout > 4*time.Hour {
		return fmt.Errorf("--script-timeout %s: at most 4h", *scriptTimeout)
	}

	c.UploadFor = pos[0]
	src := api.ImageSource{
		Channel:        *channel,
		URL:            *imageURL,
		SHA256:         *sha,
		Lane:           *lane,
		MetadataURL:    *metaURL,
		MetadataSHA256: *metaSHA,
	}
	if *imageFile != "" {
		artSHA, err := artifact(ctx, c, *imageFile)
		if err != nil {
			return fmt.Errorf("--image-file: %w", err)
		}
		src.Artifact = artSHA
	}
	if err := src.Validate(false); err != nil {
		return err
	}

	spec := api.JobSpec{
		Device:         pos[0],
		BootTimeoutSec: *bootTimeout,
		Holder:         holder(),
		Image: &api.ImageJobSpec{
			Source:                 src,
			RunDeadlineSec:         *deadline,
			WatchdogOpenTimeoutSec: *wdOpen,
			ForceStub:              *forceStub,
			AllowUnlistedModel:     *allowUnlisted,
			AllowNoOOB:             *allowNoOOB,
			CopyWiFi:               *copyWiFi,
			NoGUI:                  *noGUI,
		},
	}
	for _, t := range tests {
		spec.Tests = append(spec.Tests, api.TestSpec{Name: t, Builtin: t})
	}
	for _, t := range guiTests {
		spec.Tests = append(spec.Tests, api.TestSpec{Name: t, Builtin: t, GUI: true})
	}
	for i, list := range [][]string{scripts, guiScripts} {
		for _, p := range list {
			s, err := c.Upload(ctx, p)
			if err != nil {
				return err
			}
			name := strings.TrimSuffix(filepath.Base(p), filepath.Ext(p))
			spec.Tests = append(spec.Tests, api.TestSpec{Name: name, Script: s, GUI: i == 1, TimeoutSec: int(scriptTimeout.Seconds())})
		}
	}
	files, err := payloadFiles(ctx, c, payload)
	if err != nil {
		return err
	}
	if spec.Tests, err = withPayload(spec.Tests, files); err != nil {
		return err
	}
	return submit(ctx, c, spec, *noWait)
}
