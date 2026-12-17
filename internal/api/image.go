package api

import (
	"fmt"
	"regexp"
	"strings"
)

// A/B image testing: Slot A is the Mac's control Linux install (persistent
// default in asahi-bless, running lab-agent). Slot B is a second Linux
// install on the same Mac whose ESP, Boot, and Root partitions are rewritten
// from Slot A before a one-shot boot (`asahi-bless --next`). Slot B runs
// offline, writes its results and logs to its `@log` subvolume, and reboots
// back to Slot A, which mounts Slot B's `@log` read-only and uploads everything
// to labd.
const (
	CmdImageFlash   = "image_flash"
	CmdImageHarvest = "image_harvest"
)

// Valid release channels / Omarchy lanes.
const (
	LaneStable = "stable"
	LaneRC     = "rc"
	LaneEdge   = "edge"
)

var reImageSHA256 = regexp.MustCompile(`^[0-9a-f]{64}$`)

// ValidLane reports whether lane is one of the supported Omarchy lanes.
func ValidLane(lane string) bool {
	switch lane {
	case LaneStable, LaneRC, LaneEdge:
		return true
	default:
		return false
	}
}

// ImageSource names the Omarchy Mac OS image zip to flash onto Slot B.
// Exactly one of Channel, URL, Artifact, or LocalPath must be set.
type ImageSource struct {
	Channel        string `json:"channel,omitempty"`          // stable, rc, or edge (resolved via signed catalog)
	URL            string `json:"url,omitempty"`              // direct HTTPS URL to an os-package.zip
	SHA256         string `json:"sha256,omitempty"`           // pinned 64-hex SHA-256 (required with URL)
	Artifact       string `json:"artifact,omitempty"`         // CAS sha256 uploaded to labd
	LocalPath      string `json:"local_path,omitempty"`       // local zip path (lab-agent ab-flash only; refused by labd)
	Lane           string `json:"lane,omitempty"`             // stable, rc, or edge (written to omarchy/install.conf; defaults to Channel or edge)
	MetadataURL    string `json:"metadata_url,omitempty"`     // optional installer_data.json URL
	MetadataSHA256 string `json:"metadata_sha256,omitempty"`  // optional installer_data.json SHA-256
	CatalogURL     string `json:"catalog_url,omitempty"`      // optional signed catalog URL override (testing)
}

// Validate checks that ImageSource specifies one valid image source and lane.
func (s ImageSource) Validate(allowLocal bool) error {
	count := 0
	if s.Channel != "" {
		count++
		if !ValidLane(s.Channel) {
			return fmt.Errorf("invalid image channel %q (want stable, rc, or edge)", s.Channel)
		}
	}
	if s.URL != "" {
		count++
		if !strings.HasPrefix(s.URL, "https://") {
			return fmt.Errorf("image URL must use https:// (got %q)", s.URL)
		}
		if !reImageSHA256.MatchString(strings.ToLower(s.SHA256)) {
			return fmt.Errorf("image URL requires a 64-hex --sha256")
		}
	}
	if s.Artifact != "" {
		count++
		if !reImageSHA256.MatchString(strings.ToLower(s.Artifact)) {
			return fmt.Errorf("invalid artifact sha256 %q", s.Artifact)
		}
	}
	if s.LocalPath != "" {
		if !allowLocal {
			return fmt.Errorf("local_path is only allowed for local lab-agent ab-flash")
		}
		count++
	}
	if count == 0 {
		return fmt.Errorf("image source required (channel, url+sha256, or artifact)")
	}
	if count > 1 {
		return fmt.Errorf("specify only one image source (channel, url, or artifact)")
	}
	if s.Lane != "" && !ValidLane(s.Lane) {
		return fmt.Errorf("invalid lane %q (want stable, rc, or edge)", s.Lane)
	}
	if s.SHA256 != "" && !reImageSHA256.MatchString(strings.ToLower(s.SHA256)) {
		return fmt.Errorf("invalid sha256 %q", s.SHA256)
	}
	if s.MetadataSHA256 != "" && !reImageSHA256.MatchString(strings.ToLower(s.MetadataSHA256)) {
		return fmt.Errorf("invalid metadata_sha256 %q", s.MetadataSHA256)
	}
	if s.CatalogURL != "" && !validImageHTTPURL(s.CatalogURL, allowLocal) {
		return fmt.Errorf("catalog_url must use https:// (got %q)", s.CatalogURL)
	}
	if s.MetadataURL != "" && !validImageHTTPURL(s.MetadataURL, allowLocal) {
		return fmt.Errorf("metadata_url must use https:// (got %q)", s.MetadataURL)
	}
	return nil
}

func validImageHTTPURL(u string, allowLoopbackHTTP bool) bool {
	if strings.HasPrefix(u, "https://") {
		return true
	}
	if allowLoopbackHTTP && (strings.HasPrefix(u, "http://127.0.0.1:") ||
		strings.HasPrefix(u, "http://127.0.0.1/") ||
		strings.HasPrefix(u, "http://[::1]:") ||
		strings.HasPrefix(u, "http://localhost:")) {
		return true
	}
	return false
}

// EffectiveLane returns the lane to write into omarchy/install.conf.
func (s ImageSource) EffectiveLane() string {
	if s.Lane != "" {
		return s.Lane
	}
	if s.Channel != "" {
		return s.Channel
	}
	return LaneEdge
}

// ImageFlashArgs tells Slot A's lab-agent to flash Slot B with an Omarchy OS
// image, stage the offline test overlay, arm `asahi-bless --next`, and reboot.
type ImageFlashArgs struct {
	RunID                  string      `json:"run_id"`
	Source                 ImageSource `json:"source"`
	Tests                  []TestSpec  `json:"tests,omitempty"`
	BootTimeoutSec         int         `json:"boot_timeout_sec,omitempty"`
	RunDeadlineSec         int         `json:"run_deadline_sec,omitempty"`
	WatchdogOpenTimeoutSec int         `json:"watchdog_open_timeout_sec,omitempty"`
	ForceStub              bool        `json:"force_stub,omitempty"`
	AllowUnlistedModel     bool        `json:"allow_unlisted_model,omitempty"`
	CopyWiFi               bool        `json:"copy_wifi,omitempty"`
	NoGUI                  bool        `json:"no_gui,omitempty"`
}

// ImageFlashResult is returned by Slot A right before it reboots into Slot B.
type ImageFlashResult struct {
	RunID            string  `json:"run_id"`
	PayloadSHA256    string  `json:"payload_sha256"`
	EvidenceRevision string  `json:"evidence_revision,omitempty"`
	CatalogModel     string  `json:"catalog_model,omitempty"`
	CatalogFallback  bool    `json:"catalog_fallback,omitempty"`
	Lane             string  `json:"lane"`
	StubVersion      string  `json:"stub_version,omitempty"`
	Stage1Mode       string  `json:"stage1_mode"`
	SlotBIndex       string  `json:"slot_b_index"`
	SlotBESPPartUUID string  `json:"slot_b_esp_partuuid"`
	FlashSeconds     float64 `json:"flash_seconds"`
	StubWarning      string  `json:"stub_warning,omitempty"`
}

// ImageHarvestArgs asks Slot A to mount Slot B's `@log` subvolume read-only
// and collect the offline run's structured results, artifacts, and journal.
type ImageHarvestArgs struct {
	RunID string `json:"run_id"`
}

// ImageHarvestResult is the structured result harvested from Slot B's `@log`.
type ImageHarvestResult struct {
	RunID           string       `json:"run_id"`
	ReachedSlotB    bool         `json:"reached_slot_b"`
	Kernel          string       `json:"kernel,omitempty"`
	Cmdline         string       `json:"cmdline,omitempty"`
	DTEspPartUUID   string       `json:"dt_esp_partuuid,omitempty"`
	EncryptPhase    string       `json:"encrypt_phase,omitempty"`
	FirstBootDone   bool         `json:"first_boot_done"`
	BootCheckOK     bool         `json:"boot_check_ok"`
	BootCheckOutput string       `json:"boot_check_output,omitempty"`
	FailedUnits     []string     `json:"failed_units,omitempty"`
	DesktopReady    bool         `json:"desktop_ready"`
	ProvisionError  string       `json:"provision_error,omitempty"`
	DeadlineHit     bool         `json:"deadline_hit,omitempty"`
	Tests           []TestResult `json:"tests,omitempty"`
	DurationSec     float64      `json:"duration_sec,omitempty"`
	Error           string       `json:"error,omitempty"`
	Files           []string     `json:"files,omitempty"`
	TruncatedFiles  []string     `json:"truncated_files,omitempty"`
}

// ImageJobSpec turns a labd job into an unattended A/B image flash and test
// run on a Lab-owned Mac.
type ImageJobSpec struct {
	Source                 ImageSource `json:"source"`
	RunDeadlineSec         int         `json:"run_deadline_sec,omitempty"`
	WatchdogOpenTimeoutSec int         `json:"watchdog_open_timeout_sec,omitempty"`
	ForceStub              bool        `json:"force_stub,omitempty"`
	AllowUnlistedModel     bool        `json:"allow_unlisted_model,omitempty"`
	AllowNoOOB             bool        `json:"allow_no_oob,omitempty"`
	CopyWiFi               bool        `json:"copy_wifi,omitempty"`
	NoGUI                  bool        `json:"no_gui,omitempty"`
}

// ImageResult records the Slot A flash metadata and Slot B harvested results
// for an A/B image job.
type ImageResult struct {
	Flash   *ImageFlashResult   `json:"flash,omitempty"`
	Harvest *ImageHarvestResult `json:"harvest,omitempty"`
}
