package agent

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/omacom/omarchy-maclab/internal/api"
)

func TestComputeESPLayoutBoards(t *testing.T) {
	baseMembers := []string{
		"esp/EFI/BOOT/BOOTAA64.EFI",
		"esp/EFI/Linux/omarchy_linux-aurora.efi",
		"esp/limine.conf",
		"esp/m1n1/boot.bin",
		"esp/m1n1/boot-j700.bin",
		"esp/m1n1/boot-ctxr.bin",
		"esp/m1n1/boot-ctxr-j815.bin",
		"esp/aurora/stage1.macho",
		"esp/aurora/stage1-j700.bin",
		"esp/aurora/stage1.bin",
	}
	sizes := map[string]int64{
		"esp/m1n1/boot-ctxr.bin":      15 << 20,
		"esp/m1n1/boot-ctxr-j815.bin": 14 << 20,
	}

	t.Run("M1-M3 raw drops stage1 and confined stage2", func(t *testing.T) {
		layout, err := ComputeESPLayout("j313ap", 0x8103, Stage1ModeRaw, baseMembers, sizes)
		if err != nil {
			t.Fatalf("ComputeESPLayout M1: %v", err)
		}
		if layout["esp/m1n1/boot.bin"] != "m1n1/boot.bin" {
			t.Fatalf("expected m1n1/boot.bin, got %+v", layout)
		}
		for _, drop := range []string{
			"esp/aurora/stage1.macho",
			"esp/aurora/stage1-j700.bin",
			"esp/aurora/stage1.bin",
			"esp/m1n1/boot-ctxr.bin",
			"esp/m1n1/boot-ctxr-j815.bin",
			"esp/m1n1/boot-j700.bin",
		} {
			if _, ok := layout[drop]; ok {
				t.Errorf("M1 layout should drop %s", drop)
			}
		}
	})

	t.Run("M5 macho picks board-specific boot-ctxr-j815.bin", func(t *testing.T) {
		layout, err := ComputeESPLayout("j815ap", 0x8142, Stage1ModeMachO, baseMembers, sizes)
		if err != nil {
			t.Fatalf("ComputeESPLayout M5: %v", err)
		}
		if layout["esp/m1n1/boot-ctxr-j815.bin"] != "m1n1/boot-ctxr.bin" {
			t.Fatalf("expected board-specific boot-ctxr-j815.bin -> m1n1/boot-ctxr.bin, got %+v", layout)
		}
		if _, ok := layout["esp/m1n1/boot-ctxr.bin"]; ok {
			t.Errorf("generic boot-ctxr.bin should be dropped when board-specific exists")
		}
		if _, ok := layout["esp/aurora/stage1.macho"]; ok {
			t.Errorf("stage1.macho should never be copied onto ESP")
		}
	})

	t.Run("M4 macho falls back to generic boot-ctxr.bin", func(t *testing.T) {
		layout, err := ComputeESPLayout("j616ap", 0x8132, Stage1ModeMachO, baseMembers, sizes)
		if err != nil {
			t.Fatalf("ComputeESPLayout M4: %v", err)
		}
		if layout["esp/m1n1/boot-ctxr.bin"] != "m1n1/boot-ctxr.bin" {
			t.Fatalf("expected generic boot-ctxr.bin -> m1n1/boot-ctxr.bin, got %+v", layout)
		}
		if _, ok := layout["esp/m1n1/boot-ctxr-j815.bin"]; ok {
			t.Errorf("other board's boot-ctxr-j815.bin should be dropped")
		}
	})

	t.Run("macho refuses boot-ctxr over 16 MiB", func(t *testing.T) {
		oversize := map[string]int64{
			"esp/m1n1/boot-ctxr-j815.bin": (16 << 20) + 1,
		}
		if _, err := ComputeESPLayout("j815ap", 0x8142, Stage1ModeMachO, baseMembers, oversize); err == nil {
			t.Fatal("expected error for boot-ctxr.bin > 16 MiB")
		}
	})

	t.Run("Neo pre-Mach-O maps boot-j700.bin to m1n1/boot.bin", func(t *testing.T) {
		preMachO := []string{
			"esp/limine.conf",
			"esp/m1n1/boot.bin",
			"esp/m1n1/boot-j700.bin",
			"esp/aurora/stage1-j700.bin",
		}
		layout, err := ComputeESPLayout("j700ap", 0x8132, Stage1ModeRaw, preMachO, nil)
		if err != nil {
			t.Fatalf("ComputeESPLayout Neo pre-Mach-O: %v", err)
		}
		if layout["esp/m1n1/boot-j700.bin"] != "m1n1/boot.bin" {
			t.Fatalf("expected boot-j700.bin -> m1n1/boot.bin, got %+v", layout)
		}
		if _, ok := layout["esp/m1n1/boot.bin"]; ok {
			t.Errorf("generic boot.bin should be dropped for pre-Mach-O Neo")
		}
	})
}

func TestRenderInstallConf(t *testing.T) {
	for _, lane := range []string{"stable", "rc", "edge"} {
		got, err := RenderInstallConf(lane)
		if err != nil {
			t.Fatalf("RenderInstallConf(%s): %v", lane, err)
		}
		want := fmt.Sprintf("format=1\nencrypt=0\nlane=%s\n", lane)
		if got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
	if _, err := RenderInstallConf("nightly"); err == nil {
		t.Fatal("expected error for invalid lane")
	}
}

func TestInjectWatchdogCmdline(t *testing.T) {
	orig := `timeout: 1
/+Omarchy
  //linux-aurora
  protocol: efi
  path: boot():/EFI/Linux/omarchy_linux-aurora.efi#deadbeef
  cmdline: root=UUID=4f4d5801-524f-4f54-8000-000000000001 rw panic=5 quiet
`
	patched, err := InjectWatchdogCmdline(orig, 210)
	if err != nil {
		t.Fatalf("InjectWatchdogCmdline: %v", err)
	}
	if !strings.Contains(patched, "path: boot():/EFI/Linux/omarchy_linux-aurora.efi#deadbeef") {
		t.Error("UKI path/hash line should stay untouched")
	}
	if strings.Contains(patched, "panic=5") {
		t.Error("old panic= value should be replaced")
	}
	for _, want := range []string{"panic=10", "watchdog.open_timeout=210", "systemd.watchdog_sec=0"} {
		if !strings.Contains(patched, want) {
			t.Errorf("patched limine.conf missing %q:\n%s", want, patched)
		}
	}
	if _, err := InjectWatchdogCmdline("timeout: 1\n", 180); err == nil {
		t.Fatal("expected error when no cmdline: entry exists")
	}
}

func TestCheckStubCompatibility(t *testing.T) {
	stub := &StubInfo{VGID: "EF3AAD5E-0B1C-4B5C-BA85-F5CB8E2B1E08"}
	stub.SystemVersion.ProductVersion = "26.6.2"
	members := []string{"esp/aurora/stage1.macho", "esp/m1n1/boot-ctxr.bin"}

	if warn, err := CheckStubCompatibility(stub, Stage1ModeMachO, []string{"13.5", "26.6.2"}, members, false); err != nil || warn != "" {
		t.Fatalf("expected clean match, got warn=%q err=%v", warn, err)
	}
	if _, err := CheckStubCompatibility(stub, Stage1ModeMachO, []string{"27.2"}, members, false); err == nil {
		t.Fatal("expected refusal when stub version is not in supported_fw")
	}
	if warn, err := CheckStubCompatibility(stub, Stage1ModeMachO, []string{"27.2"}, members, true); err != nil || warn == "" {
		t.Fatalf("expected warning and nil error with forceStub=true, got warn=%q err=%v", warn, err)
	}
	if _, err := CheckStubCompatibility(stub, Stage1ModeMachO, []string{"26.6.2"}, []string{"esp/m1n1/boot.bin"}, false); err == nil {
		t.Fatal("expected refusal when macho mode payload lacks stage1.macho")
	}
}

func TestABConfigValidationAndChipPredicate(t *testing.T) {
	if UsesExecuteWindow(0x8103) || UsesExecuteWindow(0x8122) || UsesExecuteWindow(0x6030) {
		t.Error("M1-M3 chips should not use execute window")
	}
	if !UsesExecuteWindow(0x8132) || !UsesExecuteWindow(0x8142) || !UsesExecuteWindow(0x6041) {
		t.Error("M4/M5 chips should use execute window")
	}
	if got := ChipIDFromCompatible([]byte("apple,j815\x00apple,t8142\x00apple,arm-platform\x00")); got != 0x8142 {
		t.Errorf("ChipIDFromCompatible = 0x%x, want 0x8142", got)
	}
	stub, err := ParseStubInfo([]byte(`{"vgid":"EF3AAD5E-0B1C-4B5C-BA85-F5CB8E2B1E08","system_version":{"ProductVersion":"26.6.2","ProductBuildVersion":"25G83"},"manifest_info":{"device_class":"j815ap","board_id":"0x26","chip_id":"0x8142"}}`))
	if err != nil {
		t.Fatalf("ParseStubInfo with hex strings: %v", err)
	}
	if stub.ManifestInfo.ChipID != 0x8142 || stub.ManifestInfo.BoardID != 0x26 {
		t.Errorf("parsed hex ids = (chip=0x%x board=0x%x), want (0x8142, 0x26)", stub.ManifestInfo.ChipID, stub.ManifestInfo.BoardID)
	}

	valid := ABConfig{
		Version:           1,
		SlotAIndex:        "2",
		SlotBIndex:        "3",
		StubVGID:          "EF3AAD5E-0B1C-4B5C-BA85-F5CB8E2B1E08",
		DeviceClass:       "j815ap",
		ChipID:            0x8142,
		Stage1Mode:        Stage1ModeMachO,
		ESPPartUUID:       "191f1ccf-9e6f-4d2b-bcf8-58f55f8a3d92",
		BootPartUUID:      "4b0bb0c8-0649-47d1-927b-66ad2711115f",
		RootPartUUID:      "fa2cde06-09bb-40ee-b228-7287c6f835d7",
		SlotAESPPartUUID:  "63790b5b-1c39-48a8-912b-374ae2e64363",
		SlotABootPartUUID: "130c7982-c646-4df9-b315-59e8bf29f9ba",
		SlotARootPartUUID: "3ba3516d-9f6c-41d4-a90f-ac512b84495f",
	}
	if err := valid.Validate(); err != nil {
		t.Fatalf("valid config failed: %v", err)
	}
	if got := valid.DeviceIdentifier(); got != "apple,j815" {
		t.Errorf("DeviceIdentifier = %q, want apple,j815", got)
	}

	overlap := valid
	overlap.SlotAESPPartUUID = valid.ESPPartUUID
	if err := overlap.Validate(); err == nil {
		t.Fatal("expected overlap between Slot A and Slot B PARTUUID to fail")
	}

	sameIdx := valid
	sameIdx.SlotBIndex = valid.SlotAIndex
	if err := sameIdx.Validate(); err == nil {
		t.Fatal("expected identical Slot A and Slot B index to fail")
	}

	dupB := valid
	dupB.BootPartUUID = valid.ESPPartUUID
	if err := dupB.Validate(); err == nil || !strings.Contains(err.Error(), "share PARTUUID") {
		t.Fatalf("expected duplicate Slot B PARTUUID refusal, got %v", err)
	}

	if err := validateSlotBPartType("Root", valid.RootPartUUID, gptTypeLinux, gptTypeLinux); err != nil {
		t.Fatalf("valid Linux parttype failed: %v", err)
	}
	if err := validateSlotBPartType("Root", valid.RootPartUUID, "7c3457ef-0000-11aa-aa11-00306543ecac", gptTypeLinux); err == nil {
		t.Fatal("expected APFS parttype for Root to fail")
	}
	slotA, slotB, nameA, nameB, err := selectABVolumes([]blessVolume{
		{Index: "1", Name: "Macintosh HD"},
		{Index: "2", Name: "Omarchy", Default: true},
		{Index: "3", Name: "Omarchy 2"},
	}, "", "")
	if err != nil || slotA != "2" || slotB != "3" || nameA != "Omarchy" || nameB != "Omarchy 2" {
		t.Fatalf("selectABVolumes = (%q, %q, %q, %q, %v)", slotA, slotB, nameA, nameB, err)
	}
}

func TestVerifyCatalogEnvelopeAndResumableCache(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	payloadBytes := []byte(strings.Repeat("omarchy-image-data-", 1024))
	sum := sha256.Sum256(payloadBytes)
	payloadSHA := hex.EncodeToString(sum[:])
	metaBytes := []byte(`{"os_list":[{"omarchy_target":"apple-silicon-full-os","supported_fw":["13.5","26.6.2"]}]}`)
	metaSum := sha256.Sum256(metaBytes)
	metaSHA := hex.EncodeToString(metaSum[:])

	signCat := func(cat SignedCatalog) signedCatalogEnvelope {
		rawCat, _ := json.Marshal(cat)
		sig := ed25519.Sign(priv, rawCat)
		return signedCatalogEnvelope{
			SchemaVersion: 1,
			Catalog:       base64.StdEncoding.EncodeToString(rawCat),
			Signature:     base64.StdEncoding.EncodeToString(sig),
		}
	}

	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/payload.zip":
			if rng := r.Header.Get("Range"); strings.HasPrefix(rng, "bytes=") {
				var start int
				fmt.Sscanf(rng, "bytes=%d-", &start)
				w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, len(payloadBytes)-1, len(payloadBytes)))
				w.WriteHeader(http.StatusPartialContent)
				w.Write(payloadBytes[start:])
				return
			}
			w.Write(payloadBytes)
		case "/installer_data.json":
			w.Write(metaBytes)
		case "/catalog-edge.signed.json":
			_ = json.NewEncoder(w).Encode(signCat(SignedCatalog{
				SchemaVersion: 4,
				Channel:       "edge",
				Sequence:      42,
				Models: []CatalogModel{
					{
						DeviceIdentifier: "apple,j313",
						Status:           "enabled",
						PayloadDigest:    "sha256:" + payloadSHA,
						MetadataDigest:   "sha256:" + metaSHA,
						EvidenceRevision: "omarchy-mac-edge-test",
						PayloadArtifact:  CatalogArtifact{SourceURL: srv.URL + "/payload.zip"},
						MetadataArtifact: CatalogArtifact{SourceURL: srv.URL + "/installer_data.json"},
					},
					{
						DeviceIdentifier: "apple,j413",
						Status:           "enabled",
						PayloadDigest:    "sha256:" + payloadSHA,
						MetadataDigest:   "sha256:" + metaSHA,
						EvidenceRevision: "omarchy-mac-edge-test",
						PayloadArtifact:  CatalogArtifact{SourceURL: srv.URL + "/payload.zip"},
						MetadataArtifact: CatalogArtifact{SourceURL: srv.URL + "/installer_data.json"},
					},
					{
						DeviceIdentifier: "apple,j999",
						Status:           "disabled",
						PayloadDigest:    "sha256:" + strings.Repeat("f", 64),
						MetadataDigest:   "sha256:" + strings.Repeat("e", 64),
					},
				},
			}))
		case "/catalog-split.signed.json":
			_ = json.NewEncoder(w).Encode(signCat(SignedCatalog{
				SchemaVersion: 4,
				Channel:       "edge",
				Sequence:      43,
				Models: []CatalogModel{
					{
						DeviceIdentifier: "apple,j313",
						Status:           "enabled",
						PayloadDigest:    "sha256:" + payloadSHA,
						MetadataDigest:   "sha256:" + metaSHA,
						PayloadArtifact:  CatalogArtifact{SourceURL: srv.URL + "/payload.zip"},
						MetadataArtifact: CatalogArtifact{SourceURL: srv.URL + "/installer_data.json"},
					},
					{
						DeviceIdentifier: "apple,j413",
						Status:           "enabled",
						PayloadDigest:    "sha256:" + strings.Repeat("1", 64),
						MetadataDigest:   "sha256:" + metaSHA,
						PayloadArtifact:  CatalogArtifact{SourceURL: srv.URL + "/payload.zip"},
						MetadataArtifact: CatalogArtifact{SourceURL: srv.URL + "/installer_data.json"},
					},
				},
			}))
		case "/catalog-split-meta.signed.json":
			_ = json.NewEncoder(w).Encode(signCat(SignedCatalog{
				SchemaVersion: 4,
				Channel:       "edge",
				Sequence:      44,
				Models: []CatalogModel{
					{
						DeviceIdentifier: "apple,j313",
						Status:           "enabled",
						PayloadDigest:    "sha256:" + payloadSHA,
						MetadataDigest:   "sha256:" + metaSHA,
						PayloadArtifact:  CatalogArtifact{SourceURL: srv.URL + "/payload.zip"},
						MetadataArtifact: CatalogArtifact{SourceURL: srv.URL + "/installer_data.json"},
					},
					{
						DeviceIdentifier: "apple,j413",
						Status:           "enabled",
						PayloadDigest:    "sha256:" + payloadSHA,
						MetadataDigest:   "sha256:" + strings.Repeat("2", 64),
						PayloadArtifact:  CatalogArtifact{SourceURL: srv.URL + "/payload.zip"},
						MetadataArtifact: CatalogArtifact{SourceURL: srv.URL + "/installer_data.json"},
					},
				},
			}))
		case "/catalog-unpinned-meta.signed.json":
			_ = json.NewEncoder(w).Encode(signCat(SignedCatalog{
				SchemaVersion: 4,
				Channel:       "edge",
				Sequence:      45,
				Models: []CatalogModel{
					{
						DeviceIdentifier: "apple,j313",
						Status:           "enabled",
						PayloadDigest:    "sha256:" + payloadSHA,
						PayloadArtifact:  CatalogArtifact{SourceURL: srv.URL + "/payload.zip"},
						MetadataArtifact: CatalogArtifact{SourceURL: srv.URL + "/installer_data.json"},
					},
				},
			}))
		case "/catalog-no-meta.signed.json":
			_ = json.NewEncoder(w).Encode(signCat(SignedCatalog{
				SchemaVersion: 4,
				Channel:       "edge",
				Sequence:      46,
				Models: []CatalogModel{
					{
						DeviceIdentifier: "apple,j313",
						Status:           "enabled",
						PayloadDigest:    "sha256:" + payloadSHA,
						PayloadArtifact:  CatalogArtifact{SourceURL: srv.URL + "/payload.zip"},
					},
				},
			}))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	// Seed a partial .part file to test HTTP Range resume, plus 2 old zips to test LRU prune.
	cacheDir := t.TempDir()
	old1 := filepath.Join(cacheDir, strings.Repeat("a", 64)+".zip")
	old2 := filepath.Join(cacheDir, strings.Repeat("b", 64)+".zip")
	_ = os.WriteFile(old1, []byte("old1"), 0o644)
	_ = os.WriteFile(old2, []byte("old2"), 0o644)
	_ = os.Chtimes(old1, time.Now().Add(-2*time.Hour), time.Now().Add(-2*time.Hour))
	_ = os.Chtimes(old2, time.Now().Add(-1*time.Hour), time.Now().Add(-1*time.Hour))
	partPath := filepath.Join(cacheDir, payloadSHA+".zip.part")
	_ = os.WriteFile(partPath, payloadBytes[:500], 0o644)

	cache := &ImageCache{
		Dir:           cacheDir,
		MaxZips:       2,
		Client:        srv.Client(),
		CatalogPubKey: pub,
	}

	// Unlisted device is refused without --allow-unlisted-model (no silent fallback).
	if _, err := cache.Resolve(context.Background(), apiImageSourceChannel(srv.URL+"/catalog-edge.signed.json"), "apple,j815", false, nil); err == nil {
		t.Fatal("expected refusal for unlisted device when allowUnlisted=false")
	}

	// Unlisted device with --allow-unlisted-model is refused when enabled models have different PayloadDigests.
	if _, err := cache.Resolve(context.Background(), apiImageSourceChannel(srv.URL+"/catalog-split.signed.json"), "apple,j815", true, nil); err == nil || !strings.Contains(err.Error(), "do not share one payloadDigest") {
		t.Fatalf("expected refusal when enabled catalog entries have differing payload digests, got %v", err)
	}

	// Unlisted device with --allow-unlisted-model is refused when enabled models have different MetadataDigests.
	if _, err := cache.Resolve(context.Background(), apiImageSourceChannel(srv.URL+"/catalog-split-meta.signed.json"), "apple,j815", true, nil); err == nil || !strings.Contains(err.Error(), "do not share one metadataDigest") {
		t.Fatalf("expected refusal when enabled catalog entries have differing metadata digests, got %v", err)
	}

	// Unlisted device with --allow-unlisted-model is refused when metadataArtifact has no uniform metadataDigest.
	if _, err := cache.Resolve(context.Background(), apiImageSourceChannel(srv.URL+"/catalog-unpinned-meta.signed.json"), "apple,j815", true, nil); err == nil || !strings.Contains(err.Error(), "metadataArtifact without a uniform metadataDigest") {
		t.Fatalf("expected refusal when metadataArtifact lacks uniform metadataDigest, got %v", err)
	}

	// Unlisted device with --allow-unlisted-model succeeds when every enabled entry shares one PayloadDigest
	// and one MetadataDigest, recording the catalog entry used, CatalogFallback=true, and supported_fw.
	unlistedResolved, err := cache.Resolve(context.Background(), apiImageSourceChannel(srv.URL+"/catalog-edge.signed.json"), "apple,j815", true, nil)
	if err != nil {
		t.Fatalf("Resolve(unlisted, allowUnlisted=true): %v", err)
	}
	if !unlistedResolved.CatalogFallback || unlistedResolved.CatalogModel != "apple,j313" || unlistedResolved.SHA256 != payloadSHA || len(unlistedResolved.SupportedFW) != 2 {
		t.Fatalf("unexpected unlisted resolved: %+v", unlistedResolved)
	}

	// Unlisted device with uniform PayloadDigest and no metadata at all succeeds with empty SupportedFW.
	noMetaResolved, err := cache.Resolve(context.Background(), apiImageSourceChannel(srv.URL+"/catalog-no-meta.signed.json"), "apple,j815", true, nil)
	if err != nil {
		t.Fatalf("Resolve(unlisted, no-meta): %v", err)
	}
	if !noMetaResolved.CatalogFallback || len(noMetaResolved.SupportedFW) != 0 {
		t.Fatalf("unexpected no-meta resolved: %+v", noMetaResolved)
	}

	// Catalog channel mismatch (requesting "stable" against an "edge"-signed catalog) must fail.
	if _, err := cache.Resolve(context.Background(), api.ImageSource{Channel: "stable", CatalogURL: srv.URL + "/catalog-edge.signed.json"}, "apple,j313", false, nil); err == nil || !strings.Contains(err.Error(), "catalog channel") {
		t.Fatalf("expected catalog channel mismatch refusal, got %v", err)
	}

	// Listed device succeeds, records CatalogModel with CatalogFallback=false, parses supported_fw, and prunes oldest zip.
	resolved, err := cache.Resolve(context.Background(), apiImageSourceChannel(srv.URL+"/catalog-edge.signed.json"), "apple,j313", false, nil)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if resolved.SHA256 != payloadSHA || len(resolved.SupportedFW) != 2 || resolved.CatalogModel != "apple,j313" || resolved.CatalogFallback {
		t.Fatalf("unexpected resolved: %+v", resolved)
	}
	if _, err := os.Stat(old1); !os.IsNotExist(err) {
		t.Errorf("expected oldest cached zip %s to be pruned", old1)
	}
	if _, err := os.Stat(old2); err != nil {
		t.Errorf("expected newer cached zip %s to remain", old2)
	}

	// Downloaded image SHA-256 mismatch must fail and delete .part.
	wrongSHA := strings.Repeat("0", 64)
	if _, err := cache.DownloadResumable(context.Background(), srv.URL+"/payload.zip", wrongSHA); err == nil || !strings.Contains(err.Error(), "sha256") {
		t.Fatalf("expected download sha256 mismatch error, got %v", err)
	}
	if _, err := os.Stat(filepath.Join(cacheDir, wrongSHA+".zip.part")); !os.IsNotExist(err) {
		t.Error("corrupt .part file must be removed after sha256 mismatch")
	}

	// Local zip SHA-256 mismatch must fail.
	if _, err := cache.Resolve(context.Background(), api.ImageSource{LocalPath: resolved.ZipPath, SHA256: wrongSHA}, "apple,j313", false, nil); err == nil || !strings.Contains(err.Error(), "sha256") {
		t.Fatalf("expected local zip sha256 mismatch error, got %v", err)
	}

	// Metadata SHA-256 mismatch must fail.
	if _, err := cache.Resolve(context.Background(), api.ImageSource{
		LocalPath:      resolved.ZipPath,
		SHA256:         payloadSHA,
		MetadataURL:    srv.URL + "/installer_data.json",
		MetadataSHA256: wrongSHA,
	}, "apple,j313", false, nil); err == nil || !strings.Contains(err.Error(), "sha256") {
		t.Fatalf("expected metadata sha256 mismatch error, got %v", err)
	}

	// Artifact source with MetadataURL fetches and verifies SupportedFW (failing closed on bad SHA).
	artFetch := func(ctx context.Context, sha, dst string) error {
		return os.WriteFile(dst, payloadBytes, 0o644)
	}
	artResolved, err := cache.Resolve(context.Background(), api.ImageSource{
		Artifact:       payloadSHA,
		MetadataURL:    srv.URL + "/installer_data.json",
		MetadataSHA256: metaSHA,
	}, "apple,j313", false, artFetch)
	if err != nil {
		t.Fatalf("Resolve(Artifact+MetadataURL): %v", err)
	}
	if len(artResolved.SupportedFW) != 2 {
		t.Fatalf("expected Artifact SupportedFW from MetadataURL, got %+v", artResolved)
	}
	if _, err := cache.Resolve(context.Background(), api.ImageSource{
		Artifact:       payloadSHA,
		MetadataURL:    srv.URL + "/installer_data.json",
		MetadataSHA256: wrongSHA,
	}, "apple,j313", false, artFetch); err == nil || !strings.Contains(err.Error(), "sha256") {
		t.Fatalf("expected Artifact metadata sha256 mismatch error, got %v", err)
	}

	// Tampered signature must fail VerifyCatalogEnvelope.
	badEnv := signedCatalogEnvelope{
		SchemaVersion: 1,
		Catalog:       base64.StdEncoding.EncodeToString([]byte(`{"schemaVersion":4,"sequence":1}`)),
		Signature:     base64.StdEncoding.EncodeToString(make([]byte, ed25519.SignatureSize)),
	}
	badBytes, _ := json.Marshal(badEnv)
	if _, err := VerifyCatalogEnvelope(badBytes, pub); err == nil {
		t.Fatal("expected VerifyCatalogEnvelope to reject bad signature")
	}

	// DownloadResumable enforces MaxZipBytes cap and cleans up .part.
	capped := &ImageCache{
		Dir:         t.TempDir(),
		MaxZipBytes: 128,
		Client:      srv.Client(),
	}
	if _, err := capped.DownloadResumable(context.Background(), srv.URL+"/payload.zip", payloadSHA); err == nil || !strings.Contains(err.Error(), "byte limit") {
		t.Fatalf("expected MaxZipBytes refusal, got %v", err)
	}
}

func TestInspectSlotAIsolationAndRewriteFstab(t *testing.T) {
	root := t.TempDir()
	_ = os.MkdirAll(filepath.Join(root, "etc/mkinitcpio.conf.d"), 0o755)
	fstab := "# comment 4F4D-5801 stays\nUUID=4F4D-5801 /boot/efi vfat defaults 0 2\nUUID=4f4d5801-424f-4f54-8000-000000000001 /boot ext4 defaults 0 2\n"
	_ = os.WriteFile(filepath.Join(root, "etc/fstab"), []byte(fstab), 0o644)

	stockParts := []lsblkDevice{
		{Path: "/dev/nvme0n1p4", UUID: OmarchyStockESPUUID, MountPoint: "/boot/efi"},
		{Path: "/dev/nvme0n1p5", UUID: OmarchyStockBootUUID, MountPoint: "/boot"},
		{Path: "/dev/nvme0n1p6", UUID: OmarchyStockRootUUID, MountPoint: "/"},
	}
	st := inspectSlotAFromParts(root, stockParts)
	if st.Isolated() {
		t.Fatal("stock Slot A should not report Isolated()")
	}
	if len(st.Problems) != 5 {
		t.Fatalf("expected 5 problems, got %d: %v", len(st.Problems), st.Problems)
	}

	rewritten := RewriteFstabUUID(fstab, OmarchyStockESPUUID, slotADefaultESPUUID)
	rewritten = RewriteFstabUUID(rewritten, OmarchyStockBootUUID, slotADefaultBootUUID)
	if !strings.Contains(rewritten, "# comment 4F4D-5801 stays") {
		t.Error("comment line in fstab should not be rewritten")
	}
	if fstabHasStockUUID(rewritten) {
		t.Errorf("rewritten fstab still has stock UUID:\n%s", rewritten)
	}

	_ = os.WriteFile(filepath.Join(root, "etc/fstab"), []byte(rewritten), 0o644)
	_ = os.WriteFile(filepath.Join(root, "etc/mkinitcpio.conf.d/99-slot-a-isolate.conf"), []byte(slotAIsolateMkinitcpioBody), 0o644)
	isolatedParts := []lsblkDevice{
		{Path: "/dev/nvme0n1p4", UUID: slotADefaultESPUUID, MountPoints: []string{"/boot/efi"}},
		{Path: "/dev/nvme0n1p5", UUID: slotADefaultBootUUID, MountPoints: []string{"/boot"}},
		{Path: "/dev/nvme0n1p6", UUID: "e3d135be-6632-4424-8298-dfc0f8224007", Children: []lsblkDevice{
			{Path: "/dev/mapper/root", UUID: "eb034d46-2ea7-40e4-8917-770ab150ed21", MountPoints: []string{"/home", "/var/log", "/var/cache/pacman/pkg", "/"}},
		}},
	}
	st2 := inspectSlotAFromParts(root, isolatedParts)
	if !st2.Isolated() {
		t.Fatalf("expected isolated Slot A, got problems: %v", st2.Problems)
	}
}

func TestABReadDTEspPartUUID(t *testing.T) {
	dir := t.TempDir()
	if got := readDTEspPartUUID(dir); got != "" {
		t.Fatalf("empty dir = %q, want empty", got)
	}
	// Legacy asahi, fallback works when aurora, is absent.
	_ = os.WriteFile(filepath.Join(dir, "asahi,efi-system-partition"), []byte("11111111-2222-3333-4444-555555555555\x00"), 0o644)
	if got := readDTEspPartUUID(dir); got != "11111111-2222-3333-4444-555555555555" {
		t.Fatalf("asahi fallback = %q", got)
	}
	// aurora, takes precedence when present.
	_ = os.WriteFile(filepath.Join(dir, "aurora,efi-system-partition"), []byte("aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee\x00"), 0o644)
	if got := readDTEspPartUUID(dir); got != "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee" {
		t.Fatalf("aurora precedence = %q", got)
	}
}

func TestABPrepPartialApplyCommitsFstabHealsDriftAndFailsOnStockRoot(t *testing.T) {
	root := t.TempDir()
	_ = os.MkdirAll(filepath.Join(root, "etc/mkinitcpio.conf.d"), 0o755)
	fstabPath := filepath.Join(root, "etc/fstab")
	origFstab := "UUID=4F4D-5801 /boot/efi vfat defaults 0 2\nUUID=4f4d5801-424f-4f54-8000-000000000001 /boot ext4 defaults 0 2\n"
	_ = os.WriteFile(fstabPath, []byte(origFstab), 0o644)

	espDone := false
	bootDone := false
	rootDone := false
	inspectFn := func(ctx context.Context) (*ABPrepStatus, error) {
		espUUID := OmarchyStockESPUUID
		if espDone {
			espUUID = slotADefaultESPUUID
		}
		bootUUID := OmarchyStockBootUUID
		if bootDone {
			bootUUID = slotADefaultBootUUID
		}
		rootUUID := OmarchyStockRootUUID
		if rootDone {
			rootUUID = "eb034d46-2ea7-40e4-8917-770ab150ed21"
		}
		parts := []lsblkDevice{
			{Path: "/dev/nvme0n1p4", UUID: espUUID, MountPoints: []string{"/boot/efi"}},
			{Path: "/dev/nvme0n1p5", UUID: bootUUID, MountPoints: []string{"/boot"}},
			{Path: "/dev/nvme0n1p6", UUID: rootUUID, MountPoints: []string{"/"}},
		}
		return inspectSlotAFromParts(root, parts), nil
	}

	// 1. ESP relabels, then /boot relabel fails: /etc/fstab MUST already have the new ESP UUID.
	_, err := PrepSlotA(context.Background(), ABPrepOptions{
		RootDir: root,
		Apply:   true,
		IsRoot:  func() bool { return true },
		Inspect: inspectFn,
		RelabelESP: func(ctx context.Context, dev string) error {
			espDone = true
			return nil
		},
		RelabelBoot: func(ctx context.Context, dev string) error {
			return os.ErrPermission
		},
		RunLimine: func(ctx context.Context) error { return nil },
	})
	if err == nil {
		t.Fatal("expected error when /boot relabel fails")
	}
	b, _ := os.ReadFile(fstabPath)
	if !strings.Contains(string(b), slotADefaultESPUUID) || strings.Contains(string(b), OmarchyStockESPUUID) {
		t.Fatalf("ESP UUID must be committed to /etc/fstab even when /boot relabel fails:\n%s", string(b))
	}

	// 2. Simulate an older stranded /etc/fstab (ESP already isolated on disk, fstab still stock).
	//    Re-run with /boot succeeding, but root still stock -> fstab heals AND PrepSlotA returns error (not nil).
	_ = os.WriteFile(fstabPath, []byte(origFstab), 0o644)
	_, err = PrepSlotA(context.Background(), ABPrepOptions{
		RootDir: root,
		Apply:   true,
		IsRoot:  func() bool { return true },
		Inspect: inspectFn,
		RelabelBoot: func(ctx context.Context, dev string) error {
			bootDone = true
			return nil
		},
		RunLimine: func(ctx context.Context) error { return nil },
	})
	if err == nil || !strings.Contains(err.Error(), "not fully isolated") {
		t.Fatalf("expected non-nil error while root FSID is still stock, got %v", err)
	}
	b, _ = os.ReadFile(fstabPath)
	if fstabHasStockUUID(string(b)) {
		t.Fatalf("drifted /etc/fstab was not self-healed on re-run:\n%s", string(b))
	}

	// 3. Once root is also isolated, PrepSlotA succeeds cleanly.
	rootDone = true
	st, err := PrepSlotA(context.Background(), ABPrepOptions{
		RootDir:      root,
		Apply:        true,
		IsRoot:       func() bool { return true },
		Inspect:      inspectFn,
		CheckMounted: func(string) (bool, error) { return true, nil },
		RunLimine:    func(context.Context) error { t.Fatal("unexpected RunLimine"); return nil },
		runCmd: func(context.Context, string, ...string) ([]byte, error) {
			t.Fatal("unexpected runCmd")
			return nil, nil
		},
		relabelFAT: func(context.Context, string, string, string) error { t.Fatal("unexpected relabelFAT"); return nil },
		runE2fsck:  func(context.Context, string) error { t.Fatal("unexpected runE2fsck"); return nil },
	})
	if err != nil || !st.Isolated() {
		t.Fatalf("expected clean isolated success, got st=%+v err=%v", st, err)
	}
}

func TestSetupABRefusesUnisolatedSlotA(t *testing.T) {
	root := t.TempDir()
	_ = os.MkdirAll(filepath.Join(root, "etc/mkinitcpio.conf.d"), 0o755)
	_ = os.WriteFile(filepath.Join(root, "etc/fstab"), []byte("UUID=4F4D-5801 /boot/efi vfat defaults 0 2\nUUID=4f4d5801-424f-4f54-8000-000000000001 /boot ext4 defaults 0 2\n"), 0o644)

	cfgPath := filepath.Join(t.TempDir(), "ab.json")
	vols := []blessVolume{
		{Index: "1", Name: "Macintosh HD"},
		{Index: "2", Name: "Omarchy", Default: true},
		{Index: "3", Name: "Omarchy"},
	}
	slotBParts := []lsblkDevice{
		{Path: "/dev/nvme0n1p8", PartUUID: "191f1ccf-9e6f-4d2b-bcf8-58f55f8a3d92", PartType: gptTypeEFI, FSType: "vfat", Size: 512 << 20},
		{Path: "/dev/nvme0n1p9", PartUUID: "4b0bb0c8-0649-47d1-927b-66ad2711115f", PartType: gptTypeLinux, FSType: "ext4", Size: 1 << 30},
		{Path: "/dev/nvme0n1p10", PartUUID: "fa2cde06-09bb-40ee-b228-7287c6f835d7", PartType: gptTypeLinux, FSType: "btrfs", Size: 30 << 30},
	}
	slotAStub := &StubInfo{VGID: "AAAAAAAA-BBBB-CCCC-DDDD-EEEEEEEEEEEE"}
	slotBStub := &StubInfo{VGID: "EF3AAD5E-0B1C-4B5C-BA85-F5CB8E2B1E08"}
	slotBStub.ManifestInfo.DeviceClass = "j815ap"
	slotBStub.ManifestInfo.ChipID = 0x8142

	stockParts := append([]lsblkDevice{
		{Path: "/dev/nvme0n1p4", PartUUID: "63790b5b-1c39-48a8-912b-374ae2e64363", PartType: gptTypeEFI, UUID: OmarchyStockESPUUID, MountPoints: []string{"/boot/efi"}},
		{Path: "/dev/nvme0n1p5", PartUUID: "130c7982-c646-4df9-b315-59e8bf29f9ba", PartType: gptTypeLinux, UUID: OmarchyStockBootUUID, MountPoints: []string{"/boot"}},
		{Path: "/dev/nvme0n1p6", PartUUID: "3ba3516d-9f6c-41d4-a90f-ac512b84495f", PartType: gptTypeLinux, UUID: OmarchyStockRootUUID, MountPoints: []string{"/"}},
	}, slotBParts...)

	opts := ABSetupOptions{
		ConfigPath:    cfgPath,
		RootDir:       root,
		ESPPartUUID:   slotBParts[0].PartUUID,
		BootPartUUID:  slotBParts[1].PartUUID,
		RootPartUUID:  slotBParts[2].PartUUID,
		ListVolumes:   func(context.Context) ([]blessVolume, error) { return vols, nil },
		ListParts:     func(context.Context) ([]lsblkDevice, error) { return stockParts, nil },
		ReadSlotAStub: func() (*StubInfo, error) { return slotAStub, nil },
		ReadStub:      func(context.Context, string) (*StubInfo, error) { return slotBStub, nil },
	}
	if _, err := SetupAB(context.Background(), opts); err == nil || !strings.Contains(err.Error(), "not isolated") {
		t.Fatalf("expected SetupAB to refuse non-isolated Slot A, got %v", err)
	}
	if _, err := os.Stat(cfgPath); !os.IsNotExist(err) {
		t.Fatalf("SetupAB must not write %s when Slot A is not isolated", cfgPath)
	}

	// Isolate Slot A and verify SetupAB succeeds and writes ab.json.
	_ = os.WriteFile(filepath.Join(root, "etc/fstab"), []byte("UUID="+slotADefaultESPUUID+" /boot/efi vfat defaults 0 2\nUUID="+slotADefaultBootUUID+" /boot ext4 defaults 0 2\n"), 0o644)
	_ = os.WriteFile(filepath.Join(root, "etc/mkinitcpio.conf.d/99-slot-a-isolate.conf"), []byte(slotAIsolateMkinitcpioBody), 0o644)
	isolatedParts := append([]lsblkDevice{
		{Path: "/dev/nvme0n1p4", PartUUID: "63790b5b-1c39-48a8-912b-374ae2e64363", PartType: gptTypeEFI, UUID: slotADefaultESPUUID, MountPoints: []string{"/boot/efi"}},
		{Path: "/dev/nvme0n1p5", PartUUID: "130c7982-c646-4df9-b315-59e8bf29f9ba", PartType: gptTypeLinux, UUID: slotADefaultBootUUID, MountPoints: []string{"/boot"}},
		{Path: "/dev/nvme0n1p6", PartUUID: "3ba3516d-9f6c-41d4-a90f-ac512b84495f", PartType: gptTypeLinux, UUID: "eb034d46-2ea7-40e4-8917-770ab150ed21", MountPoints: []string{"/"}},
	}, slotBParts...)
	opts.ListParts = func(context.Context) ([]lsblkDevice, error) { return isolatedParts, nil }
	cfg, err := SetupAB(context.Background(), opts)
	if err != nil {
		t.Fatalf("SetupAB with isolated Slot A failed: %v", err)
	}
	if cfg.DeviceClass != "j815ap" || cfg.Stage1Mode != Stage1ModeMachO {
		t.Fatalf("unexpected ABConfig: %+v", cfg)
	}
}

func TestDiscoverSlotBStaysOnSameDisk(t *testing.T) {
	// Slot B ESP and Boot are on nvme0n1, Slot B Root (nvme0n1p10) is mounted,
	// and there is BOTH an unrelated later partition on nvme0n1 (after Recovery)
	// AND an unmounted btrfs partition on USB disk sda. Discovery must refuse
	// both instead of binding either unrelated partition.
	slotBStub := &StubInfo{VGID: "EF3AAD5E-0B1C-4B5C-BA85-F5CB8E2B1E08"}
	slotAStub := &StubInfo{VGID: "AAAAAAAA-BBBB-CCCC-DDDD-EEEEEEEEEEEE"}
	parts := []lsblkDevice{
		{Name: "nvme0n1p4", Path: "/dev/nvme0n1p4", PKName: "nvme0n1", PartUUID: "63790b5b-1c39-48a8-912b-374ae2e64363", PartType: gptTypeEFI, MountPoints: []string{"/boot/efi"}},
		{Name: "nvme0n1p8", Path: "/dev/nvme0n1p8", PKName: "nvme0n1", PartUUID: "191f1ccf-9e6f-4d2b-bcf8-58f55f8a3d92", PartType: gptTypeEFI, FSType: "vfat", Size: 512 << 20},
		{Name: "nvme0n1p9", Path: "/dev/nvme0n1p9", PKName: "nvme0n1", PartUUID: "4b0bb0c8-0649-47d1-927b-66ad2711115f", PartType: gptTypeLinux, FSType: "ext4", Label: "OMARCHY_BOOT", Size: 2 << 30},
		{Name: "nvme0n1p10", Path: "/dev/nvme0n1p10", PKName: "nvme0n1", PartUUID: "fa2cde06-09bb-40ee-b228-7287c6f835d7", PartType: gptTypeLinux, FSType: "btrfs", MountPoints: []string{"/mnt/busy"}, Size: 100 << 30},
		{Name: "nvme0n1p11", Path: "/dev/nvme0n1p11", PKName: "nvme0n1", PartUUID: "84838121-8a2d-46e0-b69d-0b1d59f0b84a", PartType: "52637672-7900-11aa-aa11-00306543ecac", FSType: "apfs", Size: 5 << 30},
		{Name: "nvme0n1p12", Path: "/dev/nvme0n1p12", PKName: "nvme0n1", PartUUID: "22222222-3333-4444-5555-666666666666", PartType: gptTypeLinux, FSType: "btrfs", Size: 200 << 30},
		{Name: "sda1", Path: "/dev/sda1", PKName: "sda", PartUUID: "11111111-2222-3333-4444-555555555555", PartType: gptTypeLinux, FSType: "btrfs", Size: 500 << 30},
	}
	readStub := func(ctx context.Context, partUUID string) (*StubInfo, error) {
		if strings.EqualFold(partUUID, "191f1ccf-9e6f-4d2b-bcf8-58f55f8a3d92") {
			return slotBStub, nil
		}
		return nil, os.ErrNotExist
	}
	if _, _, _, _, err := discoverSlotBPartitions(context.Background(), parts, "63790b5b-1c39-48a8-912b-374ae2e64363", "", "", slotAStub, readStub); err == nil {
		t.Fatal("expected discoverSlotBPartitions to refuse when contiguous Slot B Root is mounted (must not skip to nvme0n1p12 or sda1)")
	}
	// Once nvme0n1p10 is unmounted, discovery picks contiguous nvme0n1p8/p9/p10 and ignores nvme0n1p12 and sda1.
	parts[3].MountPoints = nil
	esp, boot, root, _, err := discoverSlotBPartitions(context.Background(), parts, "63790b5b-1c39-48a8-912b-374ae2e64363", "", "", slotAStub, readStub)
	if err != nil {
		t.Fatalf("discoverSlotBPartitions on nvme0n1 failed: %v", err)
	}
	if esp != "191f1ccf-9e6f-4d2b-bcf8-58f55f8a3d92" || boot != "4b0bb0c8-0649-47d1-927b-66ad2711115f" || root != "fa2cde06-09bb-40ee-b228-7287c6f835d7" {
		t.Fatalf("unexpected discovered Slot B partitions: esp=%s boot=%s root=%s", esp, boot, root)
	}

	// Cross-disk contiguous layout: Slot B ESP is last on nvme0n1, followed
	// immediately in lsblk order by valid unmounted ext4 Boot + btrfs Root on
	// USB disk sda. The same-disk check must refuse this cross-disk pairing.
	crossDiskParts := []lsblkDevice{
		{Name: "nvme0n1p4", Path: "/dev/nvme0n1p4", PKName: "nvme0n1", PartUUID: "63790b5b-1c39-48a8-912b-374ae2e64363", PartType: gptTypeEFI, MountPoints: []string{"/boot/efi"}},
		{Name: "nvme0n1p8", Path: "/dev/nvme0n1p8", PKName: "nvme0n1", PartUUID: "191f1ccf-9e6f-4d2b-bcf8-58f55f8a3d92", PartType: gptTypeEFI, FSType: "vfat", Size: 512 << 20},
		{Name: "sda1", Path: "/dev/sda1", PKName: "sda", PartUUID: "4b0bb0c8-0649-47d1-927b-66ad2711115f", PartType: gptTypeLinux, FSType: "ext4", Label: "OMARCHY_BOOT", Size: 2 << 30},
		{Name: "sda2", Path: "/dev/sda2", PKName: "sda", PartUUID: "fa2cde06-09bb-40ee-b228-7287c6f835d7", PartType: gptTypeLinux, FSType: "btrfs", Size: 100 << 30},
	}
	if _, _, _, _, err := discoverSlotBPartitions(context.Background(), crossDiskParts, "63790b5b-1c39-48a8-912b-374ae2e64363", "", "", slotAStub, readStub); err == nil || !strings.Contains(err.Error(), "same disk") {
		t.Fatalf("expected same-disk refusal for cross-disk Boot/Root on sda, got %v", err)
	}
}

func TestABPrepPendingRebuildBlocksIsolationUntilLimineSucceeds(t *testing.T) {
	root := t.TempDir()
	_ = os.MkdirAll(filepath.Join(root, "etc/mkinitcpio.conf.d"), 0o755)
	_ = os.WriteFile(filepath.Join(root, "etc/fstab"), []byte("UUID="+slotADefaultESPUUID+" /boot/efi vfat defaults 0 2\nUUID="+slotADefaultBootUUID+" /boot ext4 defaults 0 2\n"), 0o644)
	parts := []lsblkDevice{
		{Path: "/dev/nvme0n1p4", UUID: slotADefaultESPUUID, MountPoints: []string{"/boot/efi"}},
		{Path: "/dev/nvme0n1p5", UUID: slotADefaultBootUUID, MountPoints: []string{"/boot"}},
		{Path: "/dev/nvme0n1p6", UUID: "eb034d46-2ea7-40e4-8917-770ab150ed21", MountPoints: []string{"/"}},
	}
	inspectFn := func(ctx context.Context) (*ABPrepStatus, error) {
		return inspectSlotAFromParts(root, parts), nil
	}

	// First apply writes drop-in, then limine-update fails.
	_, err := PrepSlotA(context.Background(), ABPrepOptions{
		RootDir:   root,
		Apply:     true,
		IsRoot:    func() bool { return true },
		Inspect:   inspectFn,
		RunLimine: func(context.Context) error { return errors.New("limine-update boom") },
	})
	if err == nil || !strings.Contains(err.Error(), "limine-update boom") {
		t.Fatalf("expected limine-update error, got %v", err)
	}
	// Inspect MUST NOT consider Slot A isolated while rebuild is pending.
	st := inspectSlotAFromParts(root, parts)
	if st.Isolated() {
		t.Fatalf("Slot A must NOT report Isolated() after failed limine-update: %+v", st)
	}

	// Re-run with working limine-update MUST retry RunLimine and clear pending state.
	limineRan := false
	st2, err := PrepSlotA(context.Background(), ABPrepOptions{
		RootDir: root,
		Apply:   true,
		IsRoot:  func() bool { return true },
		Inspect: inspectFn,
		RunLimine: func(context.Context) error {
			limineRan = true
			return nil
		},
	})
	if err != nil || !st2.Isolated() || !limineRan {
		t.Fatalf("expected retry to run limine-update and succeed: limineRan=%v st=%+v err=%v", limineRan, st2, err)
	}
}

func TestAgentImageFlashRefusesVolunteer(t *testing.T) {
	cmd := api.Command{
		ID:    "c1",
		JobID: "j1",
		Kind:  api.CmdImageFlash,
		Args:  json.RawMessage(`{"run_id":"ab-j1","source":{"channel":"edge"}}`),
	}
	for _, tc := range []struct {
		name string
		cfg  *Config
		kind string
	}{
		{name: "config enrollment volunteer", cfg: &Config{Enrollment: api.AgentEnrollment{Enrollment: api.Enrollment{Kind: api.KindVolunteer}}}},
		{name: "runtime kind volunteer", cfg: &Config{}, kind: api.KindVolunteer},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sim := NewSim(t.TempDir())
			a := New(tc.cfg, sim, nil)
			if tc.kind != "" {
				a.kind = tc.kind
			}
			_, aa, err := a.imageFlash(context.Background(), cmd, nil)
			if err == nil || !strings.Contains(err.Error(), "Volunteer") {
				t.Fatalf("expected Volunteer refusal, got err=%v", err)
			}
			if !errors.Is(err, errStageUnchanged) {
				t.Fatalf("expected errStageUnchanged, got %T (%v)", err, err)
			}
			if aa != nil {
				t.Fatalf("expected nil afterAck on refusal, got %+v", aa)
			}
		})
	}
}

func TestABPrepCommitsFstabBeforeRemountSoRemountFailureNeverStrandsSlotA(t *testing.T) {
	t.Run("ESP remount failure still commits new ESP UUID to fstab", func(t *testing.T) {
		root := t.TempDir()
		fstabPath := filepath.Join(root, "etc/fstab")
		if err := os.MkdirAll(filepath.Dir(fstabPath), 0o755); err != nil {
			t.Fatal(err)
		}
		origFstab := "UUID=" + OmarchyStockESPUUID + " /boot/efi vfat defaults 0 2\n" +
			"UUID=" + slotADefaultBootUUID + " /boot ext4 defaults 0 2\n"
		if err := os.WriteFile(fstabPath, []byte(origFstab), 0o644); err != nil {
			t.Fatal(err)
		}

		_, err := PrepSlotA(context.Background(), ABPrepOptions{
			RootDir: root,
			Apply:   true,
			IsRoot:  func() bool { return true },
			Inspect: func(context.Context) (*ABPrepStatus, error) {
				return &ABPrepStatus{
					ESPUUID:      OmarchyStockESPUUID,
					BootUUID:     slotADefaultBootUUID,
					RootUUID:     "11111111-2222-3333-4444-555555555555",
					ESPDevice:    "/dev/nvme0n1p4",
					BootDevice:   "/dev/nvme0n1p5",
					RootDevice:   "/dev/mapper/root",
					ESPIsolated:  false,
					BootIsolated: true,
					RootIsolated: true,
				}, nil
			},
			relabelFAT: func(context.Context, string, string, string) error { return nil },
			runE2fsck:  func(context.Context, string) error { t.Fatal("unexpected runE2fsck"); return nil },
			RunLimine:  func(context.Context) error { t.Fatal("unexpected RunLimine"); return nil },
			runCmd: func(ctx context.Context, name string, args ...string) ([]byte, error) {
				if name == "mount" && len(args) >= 2 && args[1] == "/boot/efi" {
					return []byte("mount busy"), errors.New("exit status 32")
				}
				return nil, nil
			},
		})
		if err == nil || !strings.Contains(err.Error(), "remount /boot/efi") {
			t.Fatalf("expected remount /boot/efi error, got %v", err)
		}
		b, _ := os.ReadFile(fstabPath)
		if !strings.Contains(string(b), slotADefaultESPUUID) || strings.Contains(string(b), OmarchyStockESPUUID) {
			t.Fatalf("ESP remount failure stranded /etc/fstab on stock UUID:\n%s", string(b))
		}
		if _, serr := os.Stat(filepath.Join(root, strings.TrimPrefix(slotAPendingRebuildPath, "/"))); serr != nil {
			t.Fatalf("expected pending rebuild marker after ESP relabel: %v", serr)
		}
	})

	t.Run("boot remount failure still commits new boot UUID to fstab", func(t *testing.T) {
		root := t.TempDir()
		fstabPath := filepath.Join(root, "etc/fstab")
		if err := os.MkdirAll(filepath.Dir(fstabPath), 0o755); err != nil {
			t.Fatal(err)
		}
		origFstab := "UUID=" + slotADefaultESPUUID + " /boot/efi vfat defaults 0 2\n" +
			"UUID=" + OmarchyStockBootUUID + " /boot ext4 defaults 0 2\n"
		if err := os.WriteFile(fstabPath, []byte(origFstab), 0o644); err != nil {
			t.Fatal(err)
		}

		_, err := PrepSlotA(context.Background(), ABPrepOptions{
			RootDir: root,
			Apply:   true,
			IsRoot:  func() bool { return true },
			Inspect: func(context.Context) (*ABPrepStatus, error) {
				return &ABPrepStatus{
					ESPUUID:      slotADefaultESPUUID,
					BootUUID:     OmarchyStockBootUUID,
					RootUUID:     "11111111-2222-3333-4444-555555555555",
					ESPDevice:    "/dev/nvme0n1p4",
					BootDevice:   "/dev/nvme0n1p5",
					RootDevice:   "/dev/mapper/root",
					ESPIsolated:  true,
					BootIsolated: false,
					RootIsolated: true,
				}, nil
			},
			relabelFAT: func(context.Context, string, string, string) error { t.Fatal("unexpected relabelFAT"); return nil },
			runE2fsck:  func(context.Context, string) error { return nil },
			RunLimine:  func(context.Context) error { t.Fatal("unexpected RunLimine"); return nil },
			runCmd: func(ctx context.Context, name string, args ...string) ([]byte, error) {
				if name == "mount" && len(args) >= 2 && args[1] == "/boot/efi" {
					return []byte("mount busy"), errors.New("exit status 32")
				}
				return nil, nil
			},
		})
		if err == nil || !strings.Contains(err.Error(), "remount /boot/efi") {
			t.Fatalf("expected remount /boot/efi error, got %v", err)
		}
		b, _ := os.ReadFile(fstabPath)
		if !strings.Contains(string(b), slotADefaultBootUUID) || strings.Contains(string(b), OmarchyStockBootUUID) {
			t.Fatalf("/boot remount failure stranded /etc/fstab on stock UUID:\n%s", string(b))
		}
		if _, serr := os.Stat(filepath.Join(root, strings.TrimPrefix(slotAPendingRebuildPath, "/"))); serr != nil {
			t.Fatalf("expected pending rebuild marker after /boot relabel: %v", serr)
		}
	})
}

func TestImageCacheCleansNestedPartPartFilesOnFailedFetchAndPrune(t *testing.T) {
	dir := t.TempDir()
	cache := &ImageCache{Dir: dir, MaxZips: 2}
	sha := strings.Repeat("b", 64)

	// Simulate Agent.fetch writing dst+".part" (i.e. <sha>.zip.part.part) and failing.
	_, err := cache.ensureCachedArtifact(context.Background(), sha, func(ctx context.Context, gotSHA, dst string) error {
		if werr := os.WriteFile(dst+".part", []byte("partial-gigabytes"), 0o644); werr != nil {
			return werr
		}
		return errors.New("network reset")
	})
	if err == nil {
		t.Fatal("expected fetch error")
	}
	nestedPart := filepath.Join(dir, sha+".zip.part.part")
	if _, serr := os.Stat(nestedPart); !os.IsNotExist(serr) {
		t.Fatalf("failed fetch left nested partial file behind: %s", nestedPart)
	}

	// Also verify prune removes stale .part/.part.part leftovers from abandoned downloads.
	stalePart := filepath.Join(dir, strings.Repeat("c", 64)+".zip.part")
	if err := os.WriteFile(stalePart, []byte("abandoned"), 0o644); err != nil {
		t.Fatal(err)
	}
	keepZip := filepath.Join(dir, strings.Repeat("d", 64)+".zip")
	if err := os.WriteFile(keepZip, []byte("good-zip"), 0o644); err != nil {
		t.Fatal(err)
	}
	cache.prune(keepZip)
	if _, serr := os.Stat(stalePart); !os.IsNotExist(serr) {
		t.Fatalf("prune did not remove stale partial file %s", stalePart)
	}
}

func TestAgentImageFlashDoesNotRaceCheckinKind(t *testing.T) {
	sim := NewSim(t.TempDir())
	a := New(&Config{}, sim, nil)
	cmd := api.Command{
		ID:    "c-race",
		JobID: "j-race",
		Kind:  api.CmdImageFlash,
		Args:  json.RawMessage(`{"run_id":"ab-race","source":{"channel":"edge"}}`),
	}
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
			}
			a.mu.Lock()
			if i%2 == 0 {
				a.kind = api.KindVolunteer
			} else {
				a.kind = api.KindLabOwned
			}
			a.mu.Unlock()
		}
	}()
	for i := 0; i < 200; i++ {
		_, _, _ = a.imageFlash(context.Background(), cmd, nil)
	}
	close(stop)
	<-done
}

func TestABPrepRemountsUseUncanceledContextOnCancel(t *testing.T) {
	t.Run("ESP remount ignores outer cancel during relabel", func(t *testing.T) {
		root := t.TempDir()
		fstabPath := filepath.Join(root, "etc/fstab")
		_ = os.MkdirAll(filepath.Dir(fstabPath), 0o755)
		_ = os.WriteFile(fstabPath, []byte("UUID="+OmarchyStockESPUUID+" /boot/efi vfat defaults 0 2\n"), 0o644)

		ctx, cancel := context.WithCancel(context.Background())
		var mountCtxErr error
		mountedESP := false
		_, _ = PrepSlotA(ctx, ABPrepOptions{
			RootDir: root,
			Apply:   true,
			IsRoot:  func() bool { return true },
			Inspect: func(context.Context) (*ABPrepStatus, error) {
				return &ABPrepStatus{
					ESPUUID:      OmarchyStockESPUUID,
					BootUUID:     slotADefaultBootUUID,
					RootUUID:     "11111111-2222-3333-4444-555555555555",
					ESPDevice:    "/dev/nvme0n1p4",
					BootDevice:   "/dev/nvme0n1p5",
					RootDevice:   "/dev/mapper/root",
					ESPIsolated:  false,
					BootIsolated: true,
					RootIsolated: true,
				}, nil
			},
			relabelFAT: func(context.Context, string, string, string) error {
				cancel()
				return nil
			},
			runCmd: func(c context.Context, name string, args ...string) ([]byte, error) {
				if name == "mount" && len(args) >= 2 && args[1] == "/boot/efi" {
					mountedESP = true
					mountCtxErr = c.Err()
				}
				return nil, nil
			},
			RunLimine: func(context.Context) error { return nil },
		})
		if !mountedESP {
			t.Fatal("expected /boot/efi remount to be attempted")
		}
		if mountCtxErr != nil {
			t.Fatalf("ESP remount received canceled context: %v", mountCtxErr)
		}
	})

	t.Run("boot and ESP remounts ignore outer cancel during tune2fs", func(t *testing.T) {
		root := t.TempDir()
		fstabPath := filepath.Join(root, "etc/fstab")
		_ = os.MkdirAll(filepath.Dir(fstabPath), 0o755)
		_ = os.WriteFile(fstabPath, []byte("UUID="+OmarchyStockBootUUID+" /boot ext4 defaults 0 2\n"), 0o644)

		ctx, cancel := context.WithCancel(context.Background())
		mountErrs := map[string]error{}
		_, _ = PrepSlotA(ctx, ABPrepOptions{
			RootDir: root,
			Apply:   true,
			IsRoot:  func() bool { return true },
			Inspect: func(context.Context) (*ABPrepStatus, error) {
				return &ABPrepStatus{
					ESPUUID:      slotADefaultESPUUID,
					BootUUID:     OmarchyStockBootUUID,
					RootUUID:     "11111111-2222-3333-4444-555555555555",
					ESPDevice:    "/dev/nvme0n1p4",
					BootDevice:   "/dev/nvme0n1p5",
					RootDevice:   "/dev/mapper/root",
					ESPIsolated:  true,
					BootIsolated: false,
					RootIsolated: true,
				}, nil
			},
			relabelFAT: func(context.Context, string, string, string) error { t.Fatal("unexpected relabelFAT"); return nil },
			runE2fsck:  func(context.Context, string) error { return nil },
			runCmd: func(c context.Context, name string, args ...string) ([]byte, error) {
				if name == "tune2fs" {
					cancel()
					return nil, nil
				}
				if name == "mount" && len(args) >= 2 {
					mountErrs[args[1]] = c.Err()
				}
				return nil, nil
			},
			RunLimine: func(context.Context) error { return nil },
		})
		for _, mp := range []string{"/boot", "/boot/efi"} {
			err, ok := mountErrs[mp]
			if !ok {
				t.Fatalf("expected %s remount to be attempted", mp)
			}
			if err != nil {
				t.Fatalf("remount %s received canceled context: %v", mp, err)
			}
		}
	})
}

func TestABPrepReportsBothRelabelAndRemountErrors(t *testing.T) {
	t.Run("ESP relabel and remount errors are both reported", func(t *testing.T) {
		root := t.TempDir()
		fstabPath := filepath.Join(root, "etc/fstab")
		_ = os.MkdirAll(filepath.Dir(fstabPath), 0o755)
		_ = os.WriteFile(fstabPath, []byte("UUID="+OmarchyStockESPUUID+" /boot/efi vfat defaults 0 2\n"), 0o644)

		_, err := PrepSlotA(context.Background(), ABPrepOptions{
			RootDir: root,
			Apply:   true,
			IsRoot:  func() bool { return true },
			Inspect: func(context.Context) (*ABPrepStatus, error) {
				return &ABPrepStatus{
					ESPUUID:      OmarchyStockESPUUID,
					BootUUID:     slotADefaultBootUUID,
					RootUUID:     "11111111-2222-3333-4444-555555555555",
					ESPDevice:    "/dev/nvme0n1p4",
					BootDevice:   "/dev/nvme0n1p5",
					RootDevice:   "/dev/mapper/root",
					ESPIsolated:  false,
					BootIsolated: true,
					RootIsolated: true,
				}, nil
			},
			relabelFAT: func(context.Context, string, string, string) error {
				return errors.New("mlabel failed: bad cluster")
			},
			runE2fsck: func(context.Context, string) error { t.Fatal("unexpected runE2fsck"); return nil },
			RunLimine: func(context.Context) error { t.Fatal("unexpected RunLimine"); return nil },
			runCmd: func(c context.Context, name string, args ...string) ([]byte, error) {
				if name == "mount" {
					return []byte("mount busy"), errors.New("exit status 32")
				}
				return nil, nil
			},
		})
		if err == nil || !strings.Contains(err.Error(), "mlabel failed") || !strings.Contains(err.Error(), "remount /boot/efi") {
			t.Fatalf("expected both relabel and remount errors, got: %v", err)
		}
	})

	t.Run("boot tune2fs and remount errors are both reported", func(t *testing.T) {
		root := t.TempDir()
		fstabPath := filepath.Join(root, "etc/fstab")
		_ = os.MkdirAll(filepath.Dir(fstabPath), 0o755)
		_ = os.WriteFile(fstabPath, []byte("UUID="+OmarchyStockBootUUID+" /boot ext4 defaults 0 2\n"), 0o644)

		_, err := PrepSlotA(context.Background(), ABPrepOptions{
			RootDir: root,
			Apply:   true,
			IsRoot:  func() bool { return true },
			Inspect: func(context.Context) (*ABPrepStatus, error) {
				return &ABPrepStatus{
					ESPUUID:      slotADefaultESPUUID,
					BootUUID:     OmarchyStockBootUUID,
					RootUUID:     "11111111-2222-3333-4444-555555555555",
					ESPDevice:    "/dev/nvme0n1p4",
					BootDevice:   "/dev/nvme0n1p5",
					RootDevice:   "/dev/mapper/root",
					ESPIsolated:  true,
					BootIsolated: false,
					RootIsolated: true,
				}, nil
			},
			relabelFAT: func(context.Context, string, string, string) error { t.Fatal("unexpected relabelFAT"); return nil },
			runE2fsck:  func(context.Context, string) error { return nil },
			RunLimine:  func(context.Context) error { t.Fatal("unexpected RunLimine"); return nil },
			runCmd: func(c context.Context, name string, args ...string) ([]byte, error) {
				if name == "tune2fs" {
					return []byte("tune2fs refused"), errors.New("exit status 1")
				}
				if name == "mount" {
					return []byte("mount busy"), errors.New("exit status 32")
				}
				return nil, nil
			},
		})
		if err == nil || !strings.Contains(err.Error(), "tune2fs") || !strings.Contains(err.Error(), "remount /boot") {
			t.Fatalf("expected both tune2fs and remount errors, got: %v", err)
		}
	})
}

func TestABPrepRequiresBootAndESPMountedBeforeLimineUpdateAndMarksPendingBeforeRelabel(t *testing.T) {
	t.Run("refuses limine-update and keeps pending marker when /boot is unmounted", func(t *testing.T) {
		root := t.TempDir()
		fstabPath := filepath.Join(root, "etc/fstab")
		dropinPath := filepath.Join(root, strings.TrimPrefix(slotAIsolateMkinitcpioPath, "/"))
		pendingPath := filepath.Join(root, strings.TrimPrefix(slotAPendingRebuildPath, "/"))
		_ = os.MkdirAll(filepath.Dir(fstabPath), 0o755)
		_ = os.MkdirAll(filepath.Dir(dropinPath), 0o755)
		_ = os.MkdirAll(filepath.Dir(pendingPath), 0o755)
		_ = os.WriteFile(fstabPath, []byte("UUID="+slotADefaultESPUUID+" /boot/efi vfat defaults 0 2\nUUID="+slotADefaultBootUUID+" /boot ext4 defaults 0 2\n"), 0o644)
		_ = os.WriteFile(dropinPath, []byte(slotAIsolateMkinitcpioBody), 0o644)
		_ = os.WriteFile(pendingPath, []byte("pending\n"), 0o644)

		limineRan := false
		_, err := PrepSlotA(context.Background(), ABPrepOptions{
			RootDir: root,
			Apply:   true,
			IsRoot:  func() bool { return true },
			Inspect: func(context.Context) (*ABPrepStatus, error) {
				return &ABPrepStatus{
					ESPUUID:            "",
					BootUUID:           "",
					RootUUID:           "11111111-2222-3333-4444-555555555555",
					ESPIsolated:        false,
					BootIsolated:       false,
					RootIsolated:       true,
					FstabClean:         true,
					MkinitcpioIsolated: false,
					Problems:           []string{"pending rebuild"},
				}, nil
			},
			CheckMounted: func(mp string) (bool, error) {
				return mp != "/boot", nil
			},
			RunLimine: func(context.Context) error {
				limineRan = true
				return nil
			},
		})
		if err == nil || !strings.Contains(err.Error(), "/boot") {
			t.Fatalf("expected error refusing limine-update while /boot is unmounted, got %v", err)
		}
		if limineRan {
			t.Fatal("limine-update ran while /boot was unmounted")
		}
		if _, serr := os.Stat(pendingPath); serr != nil {
			t.Fatalf("pending rebuild marker was cleared despite unmounted /boot: %v", serr)
		}
	})

	t.Run("writes pending rebuild marker before relabeling ESP or /boot", func(t *testing.T) {
		root := t.TempDir()
		fstabPath := filepath.Join(root, "etc/fstab")
		dropinPath := filepath.Join(root, strings.TrimPrefix(slotAIsolateMkinitcpioPath, "/"))
		pendingPath := filepath.Join(root, strings.TrimPrefix(slotAPendingRebuildPath, "/"))
		_ = os.MkdirAll(filepath.Dir(fstabPath), 0o755)
		_ = os.MkdirAll(filepath.Dir(dropinPath), 0o755)
		_ = os.WriteFile(fstabPath, []byte("UUID="+OmarchyStockESPUUID+" /boot/efi vfat defaults 0 2\nUUID="+slotADefaultBootUUID+" /boot ext4 defaults 0 2\n"), 0o644)
		_ = os.WriteFile(dropinPath, []byte(slotAIsolateMkinitcpioBody), 0o644)

		markerExistedDuringRelabel := false
		_, err := PrepSlotA(context.Background(), ABPrepOptions{
			RootDir: root,
			Apply:   true,
			IsRoot:  func() bool { return true },
			Inspect: func(context.Context) (*ABPrepStatus, error) {
				return &ABPrepStatus{
					ESPUUID:            OmarchyStockESPUUID,
					BootUUID:           slotADefaultBootUUID,
					RootUUID:           "11111111-2222-3333-4444-555555555555",
					ESPDevice:          "/dev/nvme0n1p4",
					BootDevice:         "/dev/nvme0n1p5",
					RootDevice:         "/dev/mapper/root",
					ESPIsolated:        false,
					BootIsolated:       true,
					RootIsolated:       true,
					FstabClean:         false,
					MkinitcpioIsolated: true,
				}, nil
			},
			RelabelESP: func(context.Context, string) error {
				if _, serr := os.Stat(pendingPath); serr == nil {
					markerExistedDuringRelabel = true
				}
				return errors.New("simulated crash mid-relabel")
			},
			RunLimine: func(context.Context) error { t.Fatal("unexpected RunLimine"); return nil },
			runCmd: func(context.Context, string, ...string) ([]byte, error) {
				t.Fatal("unexpected runCmd")
				return nil, nil
			},
			relabelFAT: func(context.Context, string, string, string) error { t.Fatal("unexpected relabelFAT"); return nil },
			runE2fsck:  func(context.Context, string) error { t.Fatal("unexpected runE2fsck"); return nil },
		})
		if err == nil {
			t.Fatal("expected relabel error")
		}
		if !markerExistedDuringRelabel {
			t.Fatal("pending rebuild marker was not written before ESP relabel started")
		}
	})

	t.Run("isMountpointInMountinfo matches exact mountpoint entries", func(t *testing.T) {
		sample := "28 1 259:2 / / rw,relatime - btrfs /dev/mapper/root rw\n" +
			"41 28 259:5 / /boot-other rw,relatime - ext4 /dev/nvme0n1p9 rw\n" +
			"42 28 259:4 / /boot/efi rw,relatime - vfat /dev/nvme0n1p4 rw\n"
		if isMountpointInMountinfo(sample, "/boot") {
			t.Fatal("expected /boot to be unmounted (must not match /boot-other or /boot/efi)")
		}
		if !isMountpointInMountinfo(sample, "/boot/efi") {
			t.Fatal("expected /boot/efi to match")
		}
	})
}

type cancelDuringFlashSim struct {
	*Sim
	onFlash func(ctx context.Context) (*api.ImageFlashResult, error)
}

func (c *cancelDuringFlashSim) FlashImage(ctx context.Context, job string, args api.ImageFlashArgs, fetch Fetcher) (*api.ImageFlashResult, error) {
	return c.onFlash(ctx)
}

func TestAgentImageFlashRefusesToArmWhenContextCanceled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sim := &cancelDuringFlashSim{
		Sim: NewSim(t.TempDir()),
		onFlash: func(context.Context) (*api.ImageFlashResult, error) {
			cancel()
			return &api.ImageFlashResult{RunID: "ab-canceled", SlotBIndex: "3"}, nil
		},
	}
	a := New(&Config{}, sim, nil)
	cmd := api.Command{
		ID:    "c-cancel-arm",
		JobID: "j-cancel-arm",
		Kind:  api.CmdImageFlash,
		Args:  json.RawMessage(`{"run_id":"ab-canceled","source":{"channel":"edge"}}`),
	}
	_, aa, err := a.imageFlash(ctx, cmd, nil)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled when ctx canceled during FlashImage, got err=%v", err)
	}
	if aa != nil {
		t.Fatalf("expected nil afterAck when ctx is canceled (must not arm Slot B), got %+v", aa)
	}
}
