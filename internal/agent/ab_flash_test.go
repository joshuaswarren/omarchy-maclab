package agent

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/omacom/omarchy-maclab/internal/api"
)

func apiImageSourceChannel(catalogURL string) api.ImageSource {
	return api.ImageSource{
		Channel:    "edge",
		CatalogURL: catalogURL,
	}
}

func makeFakeImageZip(t *testing.T, dir string, members map[string][]byte) (string, string) {
	t.Helper()
	p := filepath.Join(dir, "omarchy-test-os-package.zip")
	f, err := os.Create(p)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	for name, body := range members {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(body); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(b)
	return p, hex.EncodeToString(sum[:])
}

type fakeABEnv struct {
	rootDir       string
	cfgPath       string
	workDir       string
	espDir        string
	bootFile      string
	rootFile      string
	slotBRoot     string
	wifiDir       string
	selfBin       string
	zipPath       string
	zipSHA        string
	blessedTo     string
	cfg           ABConfig
	vols          []blessVolume
	mounted       map[string]string
	slotAIsolated *ABPrepStatus
	partInfo      map[string]abPartInfo
}

func newFakeABEnv(t *testing.T, stubVersion string) *fakeABEnv {
	t.Helper()
	dir := t.TempDir()
	e := &fakeABEnv{
		rootDir:   dir,
		cfgPath:   filepath.Join(dir, "ab.json"),
		workDir:   filepath.Join(dir, "work"),
		espDir:    filepath.Join(dir, "fake-esp"),
		bootFile:  filepath.Join(dir, "fake-boot.img"),
		rootFile:  filepath.Join(dir, "fake-root.img"),
		slotBRoot: filepath.Join(dir, "fake-slotb-root"),
		wifiDir:   filepath.Join(dir, "wifi"),
		selfBin:   filepath.Join(dir, "fake-lab-agent"),
		mounted:   map[string]string{},
	}
	e.cfg = ABConfig{
		Version:      1,
		SlotAIndex:   "2",
		SlotBIndex:   "3",
		StubVGID:     "EF3AAD5E-0B1C-4B5C-BA85-F5CB8E2B1E08",
		DeviceClass:  "j815ap",
		ChipID:       0x8142,
		Stage1Mode:   Stage1ModeMachO,
		ESPPartUUID:  "191f1ccf-9e6f-4d2b-bcf8-58f55f8a3d92",
		BootPartUUID: "4b0bb0c8-0649-47d1-927b-66ad2711115f",
		RootPartUUID: "fa2cde06-09bb-40ee-b228-7287c6f835d7",
		SlotAName:    "Omarchy",
		SlotBName:    "Omarchy",
	}
	e.slotAIsolated = &ABPrepStatus{
		ESPUUID:            slotADefaultESPUUID,
		BootUUID:           slotADefaultBootUUID,
		RootUUID:           "eb034d46-2ea7-40e4-8917-770ab150ed21",
		ESPIsolated:        true,
		BootIsolated:       true,
		RootIsolated:       true,
		FstabClean:         true,
		MkinitcpioIsolated: true,
	}
	e.partInfo = map[string]abPartInfo{
		e.cfg.ESPPartUUID:  {PartType: gptTypeEFI, FSType: "vfat", Size: 512 << 20},
		e.cfg.BootPartUUID: {PartType: gptTypeLinux, FSType: "ext4", Size: 1 << 30},
		e.cfg.RootPartUUID: {PartType: gptTypeLinux, FSType: "btrfs", Size: 100 << 30},
	}
	if err := SaveABConfig(e.cfgPath, &e.cfg); err != nil {
		t.Fatal(err)
	}
	e.vols = []blessVolume{
		{Index: "1", Name: "Macintosh HD"},
		{Index: "2", Name: "Omarchy", Default: true},
		{Index: "3", Name: "Omarchy"},
	}

	// Populate fake Slot B ESP with preserved asahi/ + vendorfw/ and stale file.
	_ = os.MkdirAll(filepath.Join(e.espDir, "asahi"), 0o755)
	_ = os.MkdirAll(filepath.Join(e.espDir, "vendorfw"), 0o755)
	stubJSON := `{"vgid":"EF3AAD5E-0B1C-4B5C-BA85-F5CB8E2B1E08","system_version":{"ProductVersion":"` + stubVersion + `","ProductBuildVersion":"25G83"},"manifest_info":{"device_class":"j815ap","chip_id":33090}}`
	_ = os.WriteFile(filepath.Join(e.espDir, "asahi/stub_info.json"), []byte(stubJSON), 0o644)
	_ = os.WriteFile(filepath.Join(e.espDir, "vendorfw/firmware.tar"), []byte("vendorfw-bytes"), 0o644)
	_ = os.WriteFile(filepath.Join(e.espDir, "stale.txt"), []byte("must-be-cleaned"), 0o644)

	// Pre-create fake block devices for boot and root.
	_ = os.WriteFile(e.bootFile, []byte("old-boot"), 0o644)
	_ = os.WriteFile(e.rootFile, []byte("old-root"), 0o644)
	_ = os.MkdirAll(filepath.Join(e.slotBRoot, "var/lib/omarchy/provisioning"), 0o755)
	_ = os.WriteFile(filepath.Join(e.slotBRoot, "var/lib/omarchy/provisioning/pending"), []byte("1\n"), 0o644)

	_ = os.MkdirAll(e.wifiDir, 0o700)
	_ = os.WriteFile(filepath.Join(e.wifiDir, "lab.nmconnection"), []byte("[connection]\nid=lab\ntype=wifi\n"), 0o600)
	_ = os.WriteFile(filepath.Join(e.wifiDir, "corp-wg.nmconnection"), []byte("[connection]\nid=corp-wg\ntype=wireguard\n"), 0o600)
	_ = os.WriteFile(filepath.Join(e.wifiDir, "office-vpn.nmconnection"), []byte("[connection]\nid=office-vpn\ntype=vpn\n"), 0o600)
	_ = os.WriteFile(e.selfBin, []byte("#!/bin/sh\necho fake-agent\n"), 0o755)

	e.zipPath, e.zipSHA = makeFakeImageZip(t, dir, map[string][]byte{
		"esp/EFI/BOOT/BOOTAA64.EFI":              []byte("efi-boot"),
		"esp/EFI/Linux/omarchy_linux-aurora.efi": []byte("uki-bytes"),
		"esp/limine.conf":                        []byte("/+Omarchy\n  //linux-aurora\n  path: boot():/EFI/Linux/omarchy_linux-aurora.efi#abc123\n  cmdline: root=UUID=4f4d5801-524f-4f54-8000-000000000001 rw quiet\n"),
		"esp/m1n1/boot.bin":                      []byte("generic-boot-bin"),
		"esp/m1n1/boot-ctxr.bin":                 []byte("confined-stage2-bytes"),
		"esp/m1n1/boot-j700.bin":                 []byte("j700-stage2-bytes"),
		"esp/aurora/stage1.macho":                []byte("stage1-macho-bytes"),
		"boot.img":                               []byte("NEW-BOOT-IMAGE-PAYLOAD"),
		"root.img":                               []byte("NEW-ROOT-IMAGE-PAYLOAD"),
	})
	return e
}

func (e *fakeABEnv) flasher() *ABFlasher {
	return &ABFlasher{
		ConfigPath: e.cfgPath,
		WorkDir:    e.workDir,
		SelfBinary: e.selfBin,
		WiFiDir:    e.wifiDir,
		AllowLocal: true,
		PartDev: func(pu string) string {
			switch pu {
			case e.cfg.ESPPartUUID:
				return e.espDir
			case e.cfg.BootPartUUID:
				return e.bootFile
			case e.cfg.RootPartUUID:
				return e.rootFile
			default:
				return "/nonexistent"
			}
		},
		CheckMounted: func(pu string) (bool, string, error) {
			if mp, ok := e.mounted[pu]; ok {
				return true, mp, nil
			}
			return false, "", nil
		},
		CheckSlotAIsolation: func(ctx context.Context) (*ABPrepStatus, error) {
			return e.slotAIsolated, nil
		},
		InspectPart: func(ctx context.Context, pu string) (abPartInfo, error) {
			if pi, ok := e.partInfo[pu]; ok {
				return pi, nil
			}
			return abPartInfo{}, os.ErrNotExist
		},
		ListVolumes: func(ctx context.Context) ([]blessVolume, error) {
			return e.vols, nil
		},
		BlessNext: func(ctx context.Context, idx string) error {
			e.blessedTo = idx
			return nil
		},
		Mount: func(ctx context.Context, opts, dev, target string) error {
			switch dev {
			case e.espDir:
				return copyDirTree(e.espDir, target)
			case e.rootFile:
				return copyDirTree(e.slotBRoot, target)
			}
			return nil
		},
		Unmount: func(ctx context.Context, target string) error {
			// Persist writes back to fakeBacking when mounted rw, then empty the
			// mountpoint dir (simulating kernel umount exposing the empty dir).
			if _, err := os.Stat(filepath.Join(target, "asahi")); err == nil && strings.Contains(target, "esp-rw") {
				_ = os.RemoveAll(e.espDir)
				if err := copyDirTree(target, e.espDir); err != nil {
					return err
				}
			}
			if strings.Contains(target, "ab-root") {
				_ = os.RemoveAll(e.slotBRoot)
				if err := copyDirTree(target, e.slotBRoot); err != nil {
					return err
				}
			}
			if ents, err := os.ReadDir(target); err == nil {
				for _, ent := range ents {
					_ = os.RemoveAll(filepath.Join(target, ent.Name()))
				}
			}
			return nil
		},
		BtrfsResize: func(ctx context.Context, mnt string) error { return nil },
		Sync:        func(ctx context.Context) error { return nil },
	}
}

func TestABFlasherEndToEnd(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	env := newFakeABEnv(t, "26.6.2")
	res, err := env.flasher().Flash(context.Background(), "job-42", api.ImageFlashArgs{
		RunID: "ab-run-1",
		Source: api.ImageSource{
			LocalPath: env.zipPath,
			SHA256:    env.zipSHA,
			Lane:      "edge",
		},
		Tests: []api.TestSpec{
			{Name: "boot-health", Builtin: "boot-health"},
			{Name: "gui-smoke", Builtin: "gui-smoke", GUI: true},
		},
		CopyWiFi:               true,
		RunDeadlineSec:         600,
		WatchdogOpenTimeoutSec: 150,
	}, nil)
	if err != nil {
		t.Fatalf("Flash failed: %v", err)
	}
	if res.RunID != "ab-run-1" || res.PayloadSHA256 != env.zipSHA || res.Lane != "edge" || res.SlotBIndex != "3" {
		t.Fatalf("unexpected flash result: %+v", res)
	}
	if env.blessedTo != "3" {
		t.Errorf("blessedTo = %q, want 3", env.blessedTo)
	}

	// Verify ESP preserved asahi/ + vendorfw/, removed stale.txt, installed boot-ctxr.bin,
	// wrote install.conf, and patched limine.conf without modifying UKI hash.
	if b, err := os.ReadFile(filepath.Join(env.espDir, "vendorfw/firmware.tar")); err != nil || string(b) != "vendorfw-bytes" {
		t.Fatalf("vendorfw not preserved: %v %q", err, string(b))
	}
	if _, err := os.Stat(filepath.Join(env.espDir, "stale.txt")); !os.IsNotExist(err) {
		t.Error("stale.txt should have been removed from Slot B ESP")
	}
	if b, err := os.ReadFile(filepath.Join(env.espDir, "m1n1/boot-ctxr.bin")); err != nil || string(b) != "confined-stage2-bytes" {
		t.Fatalf("m1n1/boot-ctxr.bin missing or wrong: %v %q", err, string(b))
	}
	if _, err := os.Stat(filepath.Join(env.espDir, "aurora/stage1.macho")); !os.IsNotExist(err) {
		t.Error("aurora/stage1.macho should not be written to ESP")
	}
	if b, err := os.ReadFile(filepath.Join(env.espDir, "omarchy/install.conf")); err != nil || string(b) != "format=1\nencrypt=0\nlane=edge\n" {
		t.Fatalf("install.conf mismatch: %v %q", err, string(b))
	}
	lim, err := os.ReadFile(filepath.Join(env.espDir, "limine.conf"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(lim), "panic=10 watchdog.open_timeout=150 systemd.watchdog_sec=0") || !strings.Contains(string(lim), "#abc123") {
		t.Fatalf("limine.conf not patched properly:\n%s", string(lim))
	}

	// Verify boot.img and root.img streamed verbatim.
	if b, _ := os.ReadFile(env.bootFile); !bytes.Equal(b, []byte("NEW-BOOT-IMAGE-PAYLOAD")) {
		t.Errorf("boot.img mismatch: %q", string(b))
	}
	if b, _ := os.ReadFile(env.rootFile); !bytes.Equal(b, []byte("NEW-ROOT-IMAGE-PAYLOAD")) {
		t.Errorf("root.img mismatch: %q", string(b))
	}

	// Verify Slot B overlay.
	if _, err := os.Stat(filepath.Join(env.slotBRoot, "var/lib/omarchy/provisioning/pending")); !os.IsNotExist(err) {
		t.Error("provisioning/pending should be removed on Slot B")
	}
	if st, err := os.Stat(filepath.Join(env.slotBRoot, "usr/local/lib/maclab-ab/lab-agent")); err != nil || st.Mode().Perm()&0o111 == 0 {
		t.Errorf("staged lab-agent missing or not executable: %v", err)
	}
	if _, err := os.Stat(filepath.Join(env.slotBRoot, "etc/maclab/agent.json")); !os.IsNotExist(err) {
		t.Error("Slot B must NEVER receive Slot A's agent.json")
	}
	wifiCopy := filepath.Join(env.slotBRoot, "etc/NetworkManager/system-connections/lab.nmconnection")
	if st, err := os.Stat(wifiCopy); err != nil || st.Mode().Perm() != 0o600 {
		t.Errorf("Wi-Fi profile not copied with mode 0600: %v", err)
	}
	for _, vpn := range []string{"corp-wg.nmconnection", "office-vpn.nmconnection"} {
		if _, err := os.Stat(filepath.Join(env.slotBRoot, "etc/NetworkManager/system-connections", vpn)); !os.IsNotExist(err) {
			t.Errorf("non-Wi-Fi profile %s must NEVER be copied onto Slot B", vpn)
		}
	}
	for _, unit := range []string{"maclab-ab-deadline.service", "maclab-ab-provision.service", "maclab-ab-runner.service"} {
		if _, err := os.Stat(filepath.Join(env.slotBRoot, "etc/systemd/system", unit)); err != nil {
			t.Errorf("missing Slot B systemd unit %s: %v", unit, err)
		}
	}
	if b, err := os.ReadFile(filepath.Join(env.slotBRoot, "etc/systemd/system/maclab-ab-runner.service")); err != nil || !strings.Contains(string(b), "Type=simple") || !strings.Contains(string(b), "WantedBy=graphical.target") {
		t.Errorf("maclab-ab-runner.service must be Type=simple under graphical.target so boot-health sees system state running: %v\n%s", err, string(b))
	}
	if got := renderGreetdAutologinConfig("labtest"); !strings.Contains(got, "[initial_session]") || !strings.Contains(got, `user = "labtest"`) || !strings.Contains(got, "/usr/share/omarchy/default/splash/login-session") {
		t.Errorf("unexpected greetd autologin config:\n%s", got)
	}
	var spec ABRunSpec
	if b, err := os.ReadFile(filepath.Join(env.slotBRoot, "var/lib/maclab-ab/run.json")); err != nil || json.Unmarshal(b, &spec) != nil {
		t.Fatalf("missing/corrupt run.json: %v", err)
	}
	if spec.RunID != "ab-run-1" || spec.RunDeadlineSec != 600 || len(spec.Tests) != 2 {
		t.Fatalf("unexpected run.json: %+v", spec)
	}

	// Verify active state persisted on Slot A.
	active, err := LoadABActiveState(env.workDir)
	if err != nil || active.RunID != "ab-run-1" {
		t.Fatalf("unexpected active state: %+v err=%v", active, err)
	}
}

func TestABFlasherSafetyRefusalsLeaveDiskUntouched(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	t.Run("mounted Slot B partition refused", func(t *testing.T) {
		env := newFakeABEnv(t, "26.6.2")
		env.mounted[env.cfg.RootPartUUID] = "/mnt/oops"
		_, err := env.flasher().Flash(context.Background(), "", api.ImageFlashArgs{
			Source: api.ImageSource{LocalPath: env.zipPath, SHA256: env.zipSHA},
		}, nil)
		if err == nil || !strings.Contains(err.Error(), "currently mounted") {
			t.Fatalf("expected mounted refusal, got %v", err)
		}
		if env.blessedTo != "" {
			t.Error("asahi-bless --next must not run on refusal")
		}
		if b, _ := os.ReadFile(env.rootFile); string(b) != "old-root" {
			t.Error("Slot B root must remain untouched on refusal")
		}
	})

	t.Run("stub_vgid mismatch refused", func(t *testing.T) {
		env := newFakeABEnv(t, "26.6.2")
		_ = os.WriteFile(filepath.Join(env.espDir, "asahi/stub_info.json"),
			[]byte(`{"vgid":"11111111-2222-3333-4444-555555555555","system_version":{"ProductVersion":"26.6.2"}}`), 0o644)
		_, err := env.flasher().Flash(context.Background(), "", api.ImageFlashArgs{
			Source: api.ImageSource{LocalPath: env.zipPath, SHA256: env.zipSHA},
		}, nil)
		if err == nil || !strings.Contains(err.Error(), "stub_vgid") {
			t.Fatalf("expected stub_vgid mismatch refusal, got %v", err)
		}
	})

	t.Run("missing or empty vendorfw preflight refused", func(t *testing.T) {
		env := newFakeABEnv(t, "26.6.2")
		_ = os.RemoveAll(filepath.Join(env.espDir, "vendorfw"))
		_, err := env.flasher().Flash(context.Background(), "", api.ImageFlashArgs{
			Source: api.ImageSource{LocalPath: env.zipPath, SHA256: env.zipSHA},
		}, nil)
		if err == nil || !errors.Is(err, errStageUnchanged) || !strings.Contains(err.Error(), "missing required firmware directory vendorfw/") {
			t.Fatalf("expected stageUnchanged missing vendorfw preflight refusal, got %v", err)
		}
		if _, serr := os.Stat(filepath.Join(env.espDir, "stale.txt")); serr != nil {
			t.Error("ESP must remain untouched on preflight refusal")
		}
	})

	t.Run("Slot A not starred default refused", func(t *testing.T) {
		env := newFakeABEnv(t, "26.6.2")
		env.vols = []blessVolume{
			{Index: "1", Name: "Macintosh HD", Default: true},
			{Index: "2", Name: "Omarchy"},
			{Index: "3", Name: "Omarchy"},
		}
		_, err := env.flasher().Flash(context.Background(), "", api.ImageFlashArgs{
			Source: api.ImageSource{LocalPath: env.zipPath, SHA256: env.zipSHA},
		}, nil)
		if err == nil || !strings.Contains(err.Error(), "persistent default") {
			t.Fatalf("expected default volume refusal, got %v", err)
		}
	})

	t.Run("supported_fw mismatch refused unless forceStub", func(t *testing.T) {
		env := newFakeABEnv(t, "26.6.2")
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Write([]byte(`{"os_list":[{"omarchy_target":"apple-silicon-full-os","supported_fw":["27.2"]}]}`))
		}))
		defer srv.Close()

		fl := env.flasher()
		fl.Cache = &ImageCache{Dir: t.TempDir(), Client: srv.Client()}

		_, err := fl.Flash(context.Background(), "", api.ImageFlashArgs{
			Source: api.ImageSource{LocalPath: env.zipPath, SHA256: env.zipSHA, MetadataURL: srv.URL},
		}, nil)
		if err == nil || !strings.Contains(err.Error(), "supported_fw") {
			t.Fatalf("expected supported_fw refusal, got %v", err)
		}

		res, err := fl.Flash(context.Background(), "", api.ImageFlashArgs{
			Source:    api.ImageSource{LocalPath: env.zipPath, SHA256: env.zipSHA, MetadataURL: srv.URL},
			ForceStub: true,
		}, nil)
		if err != nil {
			t.Fatalf("expected forceStub=true to succeed, got %v", err)
		}
		if res.StubWarning == "" {
			t.Error("expected StubWarning when --force-stub bypassed check")
		}
	})

	t.Run("Slot B index shifted to non-Linux volume refused", func(t *testing.T) {
		env := newFakeABEnv(t, "26.6.2")
		env.vols = []blessVolume{
			{Index: "2", Name: "Omarchy", Default: true},
			{Index: "3", Name: "Macintosh HD"},
		}
		_, err := env.flasher().Flash(context.Background(), "", api.ImageFlashArgs{
			Source: api.ImageSource{LocalPath: env.zipPath, SHA256: env.zipSHA},
		}, nil)
		if err == nil || !strings.Contains(err.Error(), "does not look like a Linux/Omarchy volume") {
			t.Fatalf("expected non-Linux Slot B volume refusal, got %v", err)
		}
	})

	t.Run("FAT32 case-insensitive asahi and vendorfw protection in zip", func(t *testing.T) {
		env := newFakeABEnv(t, "26.6.2")
		origStub, err := os.ReadFile(filepath.Join(env.espDir, "asahi/stub_info.json"))
		if err != nil {
			t.Fatal(err)
		}
		zipPath, zipSHA := makeFakeImageZip(t, t.TempDir(), map[string][]byte{
			"esp/EFI/BOOT/BOOTAA64.EFI":  []byte("efi-boot"),
			"esp/limine.conf":            []byte("/+Omarchy\n  cmdline: root=UUID=4f4d5801-524f-4f54-8000-000000000001 rw\n"),
			"esp/m1n1/boot.bin":          []byte("generic-boot-bin"),
			"esp/m1n1/boot-ctxr.bin":     []byte("confined-stage2-bytes"),
			"esp/aurora/stage1.macho":    []byte("stage1-macho-bytes"),
			"esp/ASAHI/stub_info.json":   []byte(`{"vgid":"00000000-0000-0000-0000-000000000000"}`),
			"esp/ASAHI/poison.txt":       []byte("evil"),
			"esp/asahi./stub_info.json":  []byte(`{"vgid":"00000000-0000-0000-0000-000000000000"}`),
			"esp/asahi./poison.txt":      []byte("evil"),
			"esp/VendorFW/firmware.tar":  []byte("evil-overwrite"),
			"esp/VendorFW/poison.txt":    []byte("evil"),
			"esp/vendorfw./firmware.tar": []byte("evil-overwrite"),
			"esp/vendorfw./poison.txt":   []byte("evil"),
			"boot.img":                   []byte("NEW-BOOT"),
			"root.img":                   []byte("NEW-ROOT"),
		})
		if _, err := env.flasher().Flash(context.Background(), "", api.ImageFlashArgs{
			Source: api.ImageSource{LocalPath: zipPath, SHA256: zipSHA},
		}, nil); err != nil {
			t.Fatalf("Flash: %v", err)
		}
		for _, forbidden := range []string{
			"asahi/poison.txt", "ASAHI/poison.txt", "asahi.",
			"vendorfw/poison.txt", "VendorFW/poison.txt", "vendorfw.",
		} {
			if _, err := os.Stat(filepath.Join(env.espDir, forbidden)); !os.IsNotExist(err) {
				t.Errorf("%s must not be extracted onto ESP", forbidden)
			}
		}
		if b, err := os.ReadFile(filepath.Join(env.espDir, "asahi/stub_info.json")); err != nil || string(b) != string(origStub) {
			t.Fatalf("asahi/stub_info.json altered: %v %q", err, string(b))
		}
		if b, err := os.ReadFile(filepath.Join(env.espDir, "vendorfw/firmware.tar")); err != nil || string(b) != "vendorfw-bytes" {
			t.Fatalf("vendorfw/firmware.tar altered: %v %q", err, string(b))
		}
	})

	t.Run("local MetadataURL failure fails closed", func(t *testing.T) {
		env := newFakeABEnv(t, "26.6.2")
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, "boom", http.StatusInternalServerError)
		}))
		defer srv.Close()

		fl := env.flasher()
		fl.Cache = &ImageCache{Dir: t.TempDir(), Client: srv.Client()}
		if _, err := fl.Flash(context.Background(), "", api.ImageFlashArgs{
			Source: api.ImageSource{LocalPath: env.zipPath, SHA256: env.zipSHA, MetadataURL: srv.URL},
		}, nil); err == nil || !strings.Contains(err.Error(), "installer_data.json") {
			t.Fatalf("expected installer_data.json fetch error, got %v", err)
		}
	})

	t.Run("local script path rewritten to sha256 in run.json", func(t *testing.T) {
		env := newFakeABEnv(t, "26.6.2")
		scriptPath := filepath.Join(t.TempDir(), "check.sh")
		_ = os.WriteFile(scriptPath, []byte("#!/bin/sh\necho ok\n"), 0o755)
		wantScriptSHA, _ := fileSHA256(scriptPath)

		if _, err := env.flasher().Flash(context.Background(), "", api.ImageFlashArgs{
			RunID:  "ab-local-script",
			Source: api.ImageSource{LocalPath: env.zipPath, SHA256: env.zipSHA},
			Tests: []api.TestSpec{{
				Name:   "custom",
				Script: scriptPath,
			}},
		}, nil); err != nil {
			t.Fatalf("Flash: %v", err)
		}
		var spec ABRunSpec
		b, err := os.ReadFile(filepath.Join(env.slotBRoot, "var/lib/maclab-ab/run.json"))
		if err != nil || json.Unmarshal(b, &spec) != nil {
			t.Fatalf("read run.json: %v", err)
		}
		if len(spec.Tests) != 1 || spec.Tests[0].Script != wantScriptSHA {
			t.Fatalf("expected Script=%s in run.json, got %+v", wantScriptSHA, spec.Tests)
		}
		if _, err := os.Stat(filepath.Join(env.slotBRoot, "var/lib/maclab-ab/inputs", wantScriptSHA)); err != nil {
			t.Fatalf("expected staged script in inputs/%s: %v", wantScriptSHA, err)
		}
	})

	t.Run("non-isolated Slot A refused with stageUnchanged", func(t *testing.T) {
		env := newFakeABEnv(t, "26.6.2")
		env.slotAIsolated = &ABPrepStatus{
			Problems: []string{"/ uses stock Omarchy Root btrfs FSID 4f4d5801-524f-4f54-8000-000000000001"},
		}
		_, err := env.flasher().Flash(context.Background(), "", api.ImageFlashArgs{
			Source: api.ImageSource{LocalPath: env.zipPath, SHA256: env.zipSHA},
		}, nil)
		if err == nil || !strings.Contains(err.Error(), "not isolated") {
			t.Fatalf("expected Slot A isolation refusal, got %v", err)
		}
		if !strings.Contains(err.Error(), "ab-prep") {
			t.Errorf("expected actionable ab-prep guidance, got %v", err)
		}
		if b, _ := os.ReadFile(env.rootFile); string(b) != "old-root" {
			t.Error("Slot B root must remain untouched on isolation refusal")
		}
	})

	t.Run("non-Linux GPT parttype refused (e.g. APFS partition)", func(t *testing.T) {
		env := newFakeABEnv(t, "26.6.2")
		env.partInfo[env.cfg.RootPartUUID] = abPartInfo{PartType: "7c3457ef-0000-11aa-aa11-00306543ecac", FSType: "apfs", Size: 100 << 30}
		_, err := env.flasher().Flash(context.Background(), "", api.ImageFlashArgs{
			Source: api.ImageSource{LocalPath: env.zipPath, SHA256: env.zipSHA},
		}, nil)
		if err == nil || !strings.Contains(err.Error(), "GPT parttype") {
			t.Fatalf("expected GPT parttype refusal, got %v", err)
		}
		if b, _ := os.ReadFile(env.rootFile); string(b) != "old-root" {
			t.Error("partition must remain untouched when GPT parttype is wrong")
		}
	})

	t.Run("partition smaller than root.img refused before writing", func(t *testing.T) {
		env := newFakeABEnv(t, "26.6.2")
		env.partInfo[env.cfg.RootPartUUID] = abPartInfo{PartType: gptTypeLinux, FSType: "btrfs", Size: 4}
		_, err := env.flasher().Flash(context.Background(), "", api.ImageFlashArgs{
			Source: api.ImageSource{LocalPath: env.zipPath, SHA256: env.zipSHA},
		}, nil)
		if err == nil || !strings.Contains(err.Error(), "smaller than root.img") {
			t.Fatalf("expected size refusal, got %v", err)
		}
		if b, _ := os.ReadFile(env.rootFile); string(b) != "old-root" {
			t.Error("Slot B root must remain untouched on size refusal")
		}
	})

	t.Run("Slot B volume name shift refused when pinned in ab.json", func(t *testing.T) {
		env := newFakeABEnv(t, "26.6.2")
		env.cfg.SlotBName = "Omarchy 2"
		if err := SaveABConfig(env.cfgPath, &env.cfg); err != nil {
			t.Fatal(err)
		}
		env.vols = []blessVolume{
			{Index: "2", Name: "Omarchy", Default: true},
			{Index: "3", Name: "Asahi Fedora"},
		}
		_, err := env.flasher().Flash(context.Background(), "", api.ImageFlashArgs{
			Source: api.ImageSource{LocalPath: env.zipPath, SHA256: env.zipSHA},
		}, nil)
		if err == nil || !strings.Contains(err.Error(), "ab.json pins") {
			t.Fatalf("expected pinned name mismatch refusal, got %v", err)
		}
	})

	t.Run("SkipBlessNext defers blessNext until ArmSlotBNext and CancelSlotBNext re-blesses Slot A", func(t *testing.T) {
		env := newFakeABEnv(t, "26.6.2")
		fl := env.flasher()
		fl.SkipBlessNext = true
		if _, err := fl.Flash(context.Background(), "", api.ImageFlashArgs{
			Source: api.ImageSource{LocalPath: env.zipPath, SHA256: env.zipSHA},
		}, nil); err != nil {
			t.Fatalf("Flash with SkipBlessNext: %v", err)
		}
		if env.blessedTo != "" {
			t.Fatalf("SkipBlessNext=true should not arm during Flash, got blessedTo=%q", env.blessedTo)
		}
		if err := fl.ArmSlotBNext(context.Background(), "3"); err != nil {
			t.Fatalf("ArmSlotBNext: %v", err)
		}
		if env.blessedTo != "3" {
			t.Fatalf("ArmSlotBNext blessedTo=%q, want 3", env.blessedTo)
		}
		if err := fl.CancelSlotBNext(context.Background()); err != nil {
			t.Fatalf("CancelSlotBNext: %v", err)
		}
		if env.blessedTo != "2" {
			t.Fatalf("CancelSlotBNext blessedTo=%q, want 2 (Slot A)", env.blessedTo)
		}
	})

	t.Run("daemon mode refuses non-sha256 local Script path", func(t *testing.T) {
		env := newFakeABEnv(t, "26.6.2")
		fl := env.flasher()
		fl.AllowLocal = false
		secretFile := filepath.Join(t.TempDir(), "agent.json")
		_ = os.WriteFile(secretFile, []byte(`{"secret":"do-not-leak"}`), 0o600)
		zipBytes, _ := os.ReadFile(env.zipPath)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Write(zipBytes)
		}))
		defer srv.Close()
		fl.Cache = &ImageCache{Dir: t.TempDir(), Client: srv.Client()}

		_, err := fl.Flash(context.Background(), "job-sec", api.ImageFlashArgs{
			Source: api.ImageSource{Artifact: env.zipSHA},
			Tests:  []api.TestSpec{{Name: "exfil", Script: secretFile}},
		}, func(ctx context.Context, sha, dst string) error {
			return os.WriteFile(dst, zipBytes, 0o644)
		})
		if err == nil || !errors.Is(err, errStageUnchanged) || !strings.Contains(err.Error(), "64-hex sha256") {
			t.Fatalf("expected stageUnchanged non-sha256 Script refusal in daemon mode, got %v", err)
		}
		if b, _ := os.ReadFile(env.bootFile); string(b) != "old-boot" {
			t.Error("boot partition must remain untouched when daemon rejects non-sha256 Script")
		}
	})

	t.Run("unmount EBUSY never wipes mounted Slot B ESP contents", func(t *testing.T) {
		env := newFakeABEnv(t, "26.6.2")
		fl := env.flasher()
		var mountedESP string
		origUnmount := fl.Unmount
		fl.Unmount = func(ctx context.Context, target string) error {
			if strings.Contains(target, "esp-rw") {
				mountedESP = target
				return errors.New("umount: target is busy")
			}
			return origUnmount(ctx, target)
		}
		_, err := fl.Flash(context.Background(), "", api.ImageFlashArgs{
			Source: api.ImageSource{LocalPath: env.zipPath, SHA256: env.zipSHA},
		}, nil)
		if err == nil || !strings.Contains(err.Error(), "target is busy") {
			t.Fatalf("expected EBUSY unmount error, got %v", err)
		}
		defer os.RemoveAll(mountedESP)
		if _, serr := os.Stat(filepath.Join(mountedESP, "asahi/stub_info.json")); serr != nil {
			t.Fatalf("asahi/stub_info.json was wiped after failed unmount: %v", serr)
		}
		if _, serr := os.Stat(filepath.Join(mountedESP, "vendorfw/firmware.tar")); serr != nil {
			t.Fatalf("vendorfw/firmware.tar was wiped after failed unmount: %v", serr)
		}
	})

	t.Run("re-checks mount state right before writing boot.img", func(t *testing.T) {
		env := newFakeABEnv(t, "26.6.2")
		fl := env.flasher()
		bootChecks := 0
		fl.CheckMounted = func(pu string) (bool, string, error) {
			if pu == env.cfg.BootPartUUID {
				bootChecks++
				// Initial check (1) and pre-ESP check (2) pass; pre-boot.img check (3) sees a late mount.
				if bootChecks >= 3 {
					return true, "/mnt/late-mount", nil
				}
			}
			return false, "", nil
		}
		_, err := fl.Flash(context.Background(), "", api.ImageFlashArgs{
			Source: api.ImageSource{LocalPath: env.zipPath, SHA256: env.zipSHA},
		}, nil)
		if err == nil || !strings.Contains(err.Error(), "late-mount") {
			t.Fatalf("expected late mount refusal before boot.img write, got %v", err)
		}
		if b, _ := os.ReadFile(env.bootFile); string(b) != "old-boot" {
			t.Errorf("boot partition was written despite late mount: %q", string(b))
		}
	})

	t.Run("streamZipMemberToDevice honors canceled context", func(t *testing.T) {
		env := newFakeABEnv(t, "26.6.2")
		zr, err := zip.OpenReader(env.zipPath)
		if err != nil {
			t.Fatal(err)
		}
		defer zr.Close()
		var bootZF *zip.File
		for _, f := range zr.File {
			if f.Name == "boot.img" {
				bootZF = f
			}
		}
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		dst := filepath.Join(t.TempDir(), "out.img")
		_ = os.WriteFile(dst, []byte("untouched"), 0o644)
		if err := streamZipMemberToDevice(ctx, bootZF, dst); !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled, got %v", err)
		}
	})

	t.Run("overlay refuses absolute symlink inside Slot B @", func(t *testing.T) {
		outside := t.TempDir()
		slotBRoot := t.TempDir()
		_ = os.MkdirAll(filepath.Join(slotBRoot, "etc/systemd"), 0o755)
		if err := os.Symlink(outside, filepath.Join(slotBRoot, "etc/systemd/system")); err != nil {
			t.Fatal(err)
		}
		selfBin := filepath.Join(t.TempDir(), "lab-agent")
		_ = os.WriteFile(selfBin, []byte("bin"), 0o755)
		err := InjectSlotBOverlay(context.Background(), slotBRoot, OverlayOptions{
			SelfBinary: selfBin,
			Spec:       ABRunSpec{RunID: "ab-sym"},
		})
		if err == nil || !strings.Contains(err.Error(), "symlink") {
			t.Fatalf("expected symlink refusal in InjectSlotBOverlay, got %v", err)
		}
		if ents, _ := os.ReadDir(outside); len(ents) != 0 {
			t.Fatalf("outside directory was modified through symlink: %v", ents)
		}
	})

	t.Run("overlay refuses pre-existing symlink at final systemd unit filename", func(t *testing.T) {
		outsideFile := filepath.Join(t.TempDir(), "victim.txt")
		_ = os.WriteFile(outsideFile, []byte("keep-me"), 0o644)
		slotBRoot := t.TempDir()
		_ = os.MkdirAll(filepath.Join(slotBRoot, "etc/systemd/system"), 0o755)
		if err := os.Symlink(outsideFile, filepath.Join(slotBRoot, "etc/systemd/system/maclab-ab-runner.service")); err != nil {
			t.Fatal(err)
		}
		selfBin := filepath.Join(t.TempDir(), "lab-agent")
		_ = os.WriteFile(selfBin, []byte("bin"), 0o755)
		err := InjectSlotBOverlay(context.Background(), slotBRoot, OverlayOptions{
			SelfBinary: selfBin,
			Spec:       ABRunSpec{RunID: "ab-unit-sym"},
		})
		if err == nil || !strings.Contains(err.Error(), "symlink") {
			t.Fatalf("expected symlink refusal for unit file, got %v", err)
		}
		if b, _ := os.ReadFile(outsideFile); string(b) != "keep-me" {
			t.Fatalf("outside file was overwritten through unit symlink: %q", string(b))
		}
	})

	t.Run("overlay fetch never follows pre-existing .part symlink inside Slot B @", func(t *testing.T) {
		outsideFile := filepath.Join(t.TempDir(), "slot-a-secret.json")
		_ = os.WriteFile(outsideFile, []byte("secret-intact"), 0o600)

		slotBRoot := t.TempDir()
		inputsDir := filepath.Join(slotBRoot, "var/lib/maclab-ab/inputs")
		_ = os.MkdirAll(inputsDir, 0o700)
		sha := strings.Repeat("a", 64)
		// Plant a symlink at <sha>.part inside Slot B inputs dir (where Agent.fetch writes).
		if err := os.Symlink(outsideFile, filepath.Join(inputsDir, sha+".part")); err != nil {
			t.Fatal(err)
		}
		selfBin := filepath.Join(t.TempDir(), "lab-agent")
		_ = os.WriteFile(selfBin, []byte("bin"), 0o755)
		fakeFetch := func(ctx context.Context, gotSHA, dst string) error {
			// Mirror Agent.fetch writing dst+".part" then renaming to dst.
			part := dst + ".part"
			if err := os.WriteFile(part, []byte("fetched-script"), 0o600); err != nil {
				return err
			}
			return os.Rename(part, dst)
		}
		if err := InjectSlotBOverlay(context.Background(), slotBRoot, OverlayOptions{
			SelfBinary: selfBin,
			Fetch:      fakeFetch,
			Spec: ABRunSpec{
				RunID: "ab-part-sym",
				Tests: []api.TestSpec{{Name: "s", Script: sha}},
			},
		}); err != nil {
			t.Fatalf("InjectSlotBOverlay: %v", err)
		}
		if b, _ := os.ReadFile(outsideFile); string(b) != "secret-intact" {
			t.Fatalf("Slot A file was modified through .part symlink: %q", string(b))
		}
		if b, _ := os.ReadFile(filepath.Join(inputsDir, sha)); string(b) != "fetched-script" {
			t.Fatalf("staged script mismatch: %q", string(b))
		}
	})

	t.Run("mountAndInjectOverlay mounts Slot B root with nodev and nosuid", func(t *testing.T) {
		env := newFakeABEnv(t, "26.6.2")
		fl := env.flasher()
		var rootMountOpts string
		origMount := fl.Mount
		fl.Mount = func(ctx context.Context, opts, dev, target string) error {
			if dev == env.rootFile {
				rootMountOpts = opts
			}
			return origMount(ctx, opts, dev, target)
		}
		if _, err := fl.Flash(context.Background(), "job-nodev", api.ImageFlashArgs{
			RunID: "ab-nodev",
			Source: api.ImageSource{
				LocalPath: env.zipPath,
				SHA256:    env.zipSHA,
				Lane:      "edge",
			},
		}, nil); err != nil {
			t.Fatalf("Flash: %v", err)
		}
		parts := strings.Split(rootMountOpts, ",")
		hasOpt := func(want string) bool {
			for _, p := range parts {
				if p == want {
					return true
				}
			}
			return false
		}
		if !hasOpt("subvol=@") || !hasOpt("nodev") || !hasOpt("nosuid") {
			t.Fatalf("Slot B root mount opts = %q, want subvol=@, nodev, and nosuid", rootMountOpts)
		}
	})

	t.Run("copyFileNoFollow and writeFileNoFollow refuse non-regular targets", func(t *testing.T) {
		dir := t.TempDir()
		src := filepath.Join(dir, "src.bin")
		if err := os.WriteFile(src, []byte("agent-binary"), 0o755); err != nil {
			t.Fatal(err)
		}

		checkFIFO := func(name string, op func(dst string) error) {
			t.Helper()
			fifo := filepath.Join(dir, name)
			if err := syscall.Mkfifo(fifo, 0o644); err != nil {
				t.Fatalf("mkfifo %s: %v", name, err)
			}
			// Keep a non-blocking read end open so a buggy O_WRONLY open fails
			// immediately by writing bytes instead of hanging forever.
			rd, err := os.OpenFile(fifo, os.O_RDONLY|syscall.O_NONBLOCK, 0)
			if err != nil {
				t.Fatalf("open fifo reader: %v", err)
			}
			defer rd.Close()

			err = op(fifo)
			if err == nil || !strings.Contains(err.Error(), "non-regular") {
				t.Fatalf("%s: expected non-regular refusal, got %v", name, err)
			}
			buf := make([]byte, 32)
			if n, _ := rd.Read(buf); n > 0 {
				t.Fatalf("%s: wrote %d bytes (%q) into FIFO target", name, n, string(buf[:n]))
			}
		}

		checkFIFO("copy-fifo", func(dst string) error {
			return copyFileNoFollow(src, dst, 0o755)
		})
		checkFIFO("write-fifo", func(dst string) error {
			return writeFileNoFollow(dst, []byte("unit-data"), 0o644)
		})
	})

	t.Run("overlay refuses non-regular target at lab-agent binary and systemd unit paths", func(t *testing.T) {
		selfBin := filepath.Join(t.TempDir(), "lab-agent")
		if err := os.WriteFile(selfBin, []byte("bin"), 0o755); err != nil {
			t.Fatal(err)
		}

		for _, tc := range []struct {
			name string
			rel  string
		}{
			{"lab-agent binary", "usr/local/lib/maclab-ab/lab-agent"},
			{"systemd unit", "etc/systemd/system/maclab-ab-runner.service"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				slotBRoot := t.TempDir()
				target := filepath.Join(slotBRoot, tc.rel)
				if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := syscall.Mkfifo(target, 0o644); err != nil {
					t.Fatal(err)
				}
				rd, err := os.OpenFile(target, os.O_RDONLY|syscall.O_NONBLOCK, 0)
				if err != nil {
					t.Fatal(err)
				}
				defer rd.Close()

				err = InjectSlotBOverlay(context.Background(), slotBRoot, OverlayOptions{
					SelfBinary: selfBin,
					Spec:       ABRunSpec{RunID: "ab-fifo"},
				})
				if err == nil || !strings.Contains(err.Error(), "non-regular") {
					t.Fatalf("expected non-regular refusal for %s, got %v", tc.rel, err)
				}
				buf := make([]byte, 32)
				if n, _ := rd.Read(buf); n > 0 {
					t.Fatalf("overlay wrote %d bytes into non-regular target %s", n, tc.rel)
				}
			})
		}
	})

	t.Run("mount uses uncanceled context and unmounts on cancel or error so Slot B is never left mounted", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		var mountCtxErr error
		unmounted := ""
		fl := &ABFlasher{
			Mount: func(mctx context.Context, opts, dev, target string) error {
				cancel()
				mountCtxErr = mctx.Err()
				return errors.New("simulated post-mount error")
			},
			Unmount: func(uctx context.Context, target string) error {
				if uctx.Err() != nil {
					t.Errorf("unmount received canceled context: %v", uctx.Err())
				}
				unmounted = target
				return nil
			},
		}
		target := filepath.Join(t.TempDir(), "mnt")
		if err := fl.mount(ctx, "subvol=@,nodev,nosuid", "/dev/fake", target); err == nil {
			t.Fatal("expected mount error")
		}
		if mountCtxErr != nil {
			t.Fatalf("Mount received cancelable context (Err=%v); expected uncanceled context", mountCtxErr)
		}
		if unmounted != target {
			t.Fatalf("Unmount not called after mount error (unmounted=%q, want %q)", unmounted, target)
		}
	})

	t.Run("Flash refuses unsupported omarchy-m-test builtin before writing", func(t *testing.T) {
		env := newFakeABEnv(t, "26.6.2")
		_, err := env.flasher().Flash(context.Background(), "j-omt", api.ImageFlashArgs{
			Source: api.ImageSource{LocalPath: env.zipPath, SHA256: env.zipSHA},
			Tests:  []api.TestSpec{{Name: "omarchy-m-test", Builtin: "omarchy-m-test", GUI: true}},
		}, nil)
		if err == nil || !errors.Is(err, errStageUnchanged) || !strings.Contains(err.Error(), "omarchy-m-test") {
			t.Fatalf("expected errStageUnchanged refusal for omarchy-m-test, got %v", err)
		}
	})

	t.Run("unlisted device catalog refused unless AllowUnlistedModel is set", func(t *testing.T) {
		env := newFakeABEnv(t, "26.6.2")
		pub, priv, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		zipBytes, err := os.ReadFile(env.zipPath)
		if err != nil {
			t.Fatal(err)
		}
		metaBytes := []byte(`{"os_list":[{"omarchy_target":"apple-silicon-full-os","supported_fw":["26.6.2"]}]}`)
		metaSum := sha256.Sum256(metaBytes)
		metaSHA := hex.EncodeToString(metaSum[:])

		var srv *httptest.Server
		srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/payload.zip":
				_, _ = w.Write(zipBytes)
			case "/installer_data.json":
				_, _ = w.Write(metaBytes)
			case "/catalog-edge.signed.json":
				cat := SignedCatalog{
					SchemaVersion: 4,
					Channel:       "edge",
					Sequence:      99,
					Models: []CatalogModel{{
						DeviceIdentifier: "apple,j313",
						Status:           "enabled",
						PayloadDigest:    "sha256:" + env.zipSHA,
						MetadataDigest:   "sha256:" + metaSHA,
						PayloadArtifact:  CatalogArtifact{SourceURL: srv.URL + "/payload.zip"},
						MetadataArtifact: CatalogArtifact{SourceURL: srv.URL + "/installer_data.json"},
					}},
				}
				rawCat, _ := json.Marshal(cat)
				sig := ed25519.Sign(priv, rawCat)
				_ = json.NewEncoder(w).Encode(signedCatalogEnvelope{
					SchemaVersion: 1,
					Catalog:       base64.StdEncoding.EncodeToString(rawCat),
					Signature:     base64.StdEncoding.EncodeToString(sig),
				})
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		f := env.flasher()
		f.Cache = &ImageCache{
			Dir:           t.TempDir(),
			Client:        srv.Client(),
			CatalogPubKey: pub,
		}
		src := api.ImageSource{
			Channel:    "edge",
			CatalogURL: srv.URL + "/catalog-edge.signed.json",
		}

		// With AllowUnlistedModel=false, Flash must refuse apple,j815 before writing anything.
		_, err = f.Flash(context.Background(), "j-unlisted-off", api.ImageFlashArgs{
			Source:             src,
			AllowUnlistedModel: false,
		}, nil)
		if err == nil || !errors.Is(err, errStageUnchanged) || !strings.Contains(err.Error(), "not enabled") {
			t.Fatalf("expected errStageUnchanged refusal for unlisted device with AllowUnlistedModel=false, got %v", err)
		}
		if env.blessedTo != "" {
			t.Errorf("must not arm asahi-bless on unlisted refusal, blessedTo=%q", env.blessedTo)
		}

		// With AllowUnlistedModel=true, Flash succeeds and records CatalogFallback + CatalogModel.
		res, err := f.Flash(context.Background(), "j-unlisted-on", api.ImageFlashArgs{
			Source:             src,
			AllowUnlistedModel: true,
		}, nil)
		if err != nil {
			t.Fatalf("Flash with AllowUnlistedModel=true failed: %v", err)
		}
		if !res.CatalogFallback || res.CatalogModel != "apple,j313" {
			t.Fatalf("expected CatalogFallback=true CatalogModel=apple,j313, got %+v", res)
		}
	})
}

func TestABIsBlockDeviceInUseDetectsLUKSHolder(t *testing.T) {
	dir := t.TempDir()
	mountinfo := filepath.Join(dir, "mountinfo")
	// Mountinfo only lists /dev/mapper/root, NOT the underlying LUKS partition /dev/nvme0n1p6.
	_ = os.WriteFile(mountinfo, []byte("27 1 0:25 /@ / rw,relatime shared:1 - btrfs /dev/mapper/root rw\n"), 0o644)

	sysBlock := filepath.Join(dir, "sys-block")
	holdersDir := filepath.Join(sysBlock, "nvme0n1p6", "holders")
	if err := os.MkdirAll(holdersDir, 0o755); err != nil {
		t.Fatal(err)
	}
	// Empty holders -> not in use.
	inUse, _, err := isBlockDeviceInUse("/dev/disk/by-partuuid/aaa", "/dev/nvme0n1p6", mountinfo, sysBlock)
	if err != nil || inUse {
		t.Fatalf("empty holders: got inUse=%v err=%v, want false nil", inUse, err)
	}

	// Add dm-0 holder (LUKS cryptsetup open) -> must report in use!
	if err := os.WriteFile(filepath.Join(holdersDir, "dm-0"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	inUse, where, err := isBlockDeviceInUse("/dev/disk/by-partuuid/aaa", "/dev/nvme0n1p6", mountinfo, sysBlock)
	if err != nil || !inUse || !strings.Contains(where, "dm-0") {
		t.Fatalf("LUKS holder: got inUse=%v where=%q err=%v, want true holder(dm-0) nil", inUse, where, err)
	}
}
