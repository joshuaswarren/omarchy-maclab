package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

const (
	// ABConfigPath stores the Mac's pinned Slot A / Slot B partition binding.
	ABConfigPath = "/etc/maclab/ab.json"

	// Stage1ModeRaw is the raw Stage 1 format (M1-M3, pre-Mach-O Neo).
	Stage1ModeRaw = "raw"
	// Stage1ModeMachO is the confined Mach-O Stage 1 format (M4, A18 Pro, M5+).
	Stage1ModeMachO = "macho"

	// Omarchy stock fixed filesystem UUIDs shipped in every release image.
	OmarchyStockESPUUID  = "4F4D-5801"
	OmarchyStockBootUUID = "4f4d5801-424f-4f54-8000-000000000001"
	OmarchyStockRootUUID = "4f4d5801-524f-4f54-8000-000000000001"
)

var (
	reUUID         = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)
	reCompatChipID = regexp.MustCompile(`^apple,t([0-9a-f]{4})$`)
)

// ABConfig pins the Slot A / Slot B partition binding on a Mac configured for
// unattended A/B image testing (/etc/maclab/ab.json).
type ABConfig struct {
	Version           int    `json:"version"`
	SlotAIndex        string `json:"slot_a_index"`
	SlotBIndex        string `json:"slot_b_index"`
	SlotAName         string `json:"slot_a_name,omitempty"`
	SlotBName         string `json:"slot_b_name,omitempty"`
	StubVGID          string `json:"stub_vgid"`
	DeviceClass       string `json:"device_class"`
	ChipID            uint32 `json:"chip_id,omitempty"`
	Stage1Mode        string `json:"stage1_mode"` // "raw" or "macho"
	ESPPartUUID       string `json:"esp_partuuid"`
	BootPartUUID      string `json:"boot_partuuid"`
	RootPartUUID      string `json:"root_partuuid"`
	SlotAESPPartUUID  string `json:"slot_a_esp_partuuid,omitempty"`
	SlotABootPartUUID string `json:"slot_a_boot_partuuid,omitempty"`
	SlotARootPartUUID string `json:"slot_a_root_partuuid,omitempty"`
}

// Normalize lowercases PARTUUIDs and uppercases StubVGID.
func (c *ABConfig) Normalize() {
	if c.Version == 0 {
		c.Version = 1
	}
	c.SlotAIndex = strings.TrimSpace(c.SlotAIndex)
	c.SlotBIndex = strings.TrimSpace(c.SlotBIndex)
	c.SlotAName = strings.TrimSpace(c.SlotAName)
	c.SlotBName = strings.TrimSpace(c.SlotBName)
	c.StubVGID = strings.ToUpper(strings.TrimSpace(c.StubVGID))
	c.DeviceClass = strings.ToLower(strings.TrimSpace(c.DeviceClass))
	c.Stage1Mode = strings.ToLower(strings.TrimSpace(c.Stage1Mode))
	c.ESPPartUUID = strings.ToLower(strings.TrimSpace(c.ESPPartUUID))
	c.BootPartUUID = strings.ToLower(strings.TrimSpace(c.BootPartUUID))
	c.RootPartUUID = strings.ToLower(strings.TrimSpace(c.RootPartUUID))
	c.SlotAESPPartUUID = strings.ToLower(strings.TrimSpace(c.SlotAESPPartUUID))
	c.SlotABootPartUUID = strings.ToLower(strings.TrimSpace(c.SlotABootPartUUID))
	c.SlotARootPartUUID = strings.ToLower(strings.TrimSpace(c.SlotARootPartUUID))
}

// Validate checks that every required field is well-formed and that Slot A and
// Slot B targets never overlap.
func (c ABConfig) Validate() error {
	if c.Version != 1 {
		return fmt.Errorf("unsupported ab.json version %d (want 1)", c.Version)
	}
	if c.SlotAIndex == "" || c.SlotBIndex == "" {
		return errors.New("ab.json: slot_a_index and slot_b_index are required")
	}
	if c.SlotAIndex == c.SlotBIndex {
		return fmt.Errorf("ab.json: slot_a_index and slot_b_index are both %q", c.SlotAIndex)
	}
	if !reUUID.MatchString(c.StubVGID) {
		return fmt.Errorf("ab.json: invalid stub_vgid %q", c.StubVGID)
	}
	if c.DeviceClass == "" {
		return errors.New("ab.json: device_class is required")
	}
	if c.Stage1Mode != Stage1ModeRaw && c.Stage1Mode != Stage1ModeMachO {
		return fmt.Errorf("ab.json: invalid stage1_mode %q (want %q or %q)", c.Stage1Mode, Stage1ModeRaw, Stage1ModeMachO)
	}
	slotB := map[string]string{
		"esp_partuuid":  strings.ToLower(c.ESPPartUUID),
		"boot_partuuid": strings.ToLower(c.BootPartUUID),
		"root_partuuid": strings.ToLower(c.RootPartUUID),
	}
	seenB := map[string]string{}
	for name, val := range slotB {
		if !reUUID.MatchString(val) {
			return fmt.Errorf("ab.json: invalid %s %q", name, val)
		}
		if prev, ok := seenB[val]; ok {
			return fmt.Errorf("ab.json: %s and %s share PARTUUID %s", prev, name, val)
		}
		seenB[val] = name
	}
	for name, val := range map[string]string{
		"slot_a_esp_partuuid":  strings.ToLower(c.SlotAESPPartUUID),
		"slot_a_boot_partuuid": strings.ToLower(c.SlotABootPartUUID),
		"slot_a_root_partuuid": strings.ToLower(c.SlotARootPartUUID),
	} {
		if val == "" {
			continue
		}
		if !reUUID.MatchString(val) {
			return fmt.Errorf("ab.json: invalid %s %q", name, val)
		}
		if bName, overlap := seenB[val]; overlap {
			return fmt.Errorf("ab.json: %s overlaps Slot B %s (%s)", name, bName, val)
		}
	}
	return nil
}

// DeviceIdentifier returns the catalog device identifier for this Mac, e.g.
// "apple,j815" from "j815ap".
func (c ABConfig) DeviceIdentifier() string {
	board := strings.TrimSuffix(strings.ToLower(c.DeviceClass), "ap")
	if board == "" {
		return ""
	}
	return "apple," + board
}

// LoadABConfig reads and validates /etc/maclab/ab.json.
func LoadABConfig(path string) (*ABConfig, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var cfg ABConfig
	if err := json.Unmarshal(b, &cfg); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	cfg.Normalize()
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	return &cfg, nil
}

// SaveABConfig validates and atomically writes ab.json.
func SaveABConfig(path string, cfg *ABConfig) error {
	cfg.Normalize()
	if err := cfg.Validate(); err != nil {
		return err
	}
	b, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	b = append(b, '\n')
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return replaceFile(path, b)
}

// flexUint32 parses a uint32 from either a JSON number (33090) or a hex/decimal
// string ("0x8142", "33090"), as asahi/stub_info.json writes hex strings.
type flexUint32 uint32

func (f *flexUint32) UnmarshalJSON(b []byte) error {
	s := strings.TrimSpace(string(b))
	if s == "" || s == "null" {
		*f = 0
		return nil
	}
	if strings.HasPrefix(s, `"`) {
		var str string
		if err := json.Unmarshal(b, &str); err != nil {
			return err
		}
		str = strings.TrimSpace(str)
		if str == "" {
			*f = 0
			return nil
		}
		v, err := strconv.ParseUint(str, 0, 32)
		if err != nil {
			return fmt.Errorf("parse uint32 %q: %w", str, err)
		}
		*f = flexUint32(v)
		return nil
	}
	var n uint32
	if err := json.Unmarshal(b, &n); err != nil {
		return err
	}
	*f = flexUint32(n)
	return nil
}

// StubInfo is the subset of asahi/stub_info.json on an Apple Silicon Linux ESP.
type StubInfo struct {
	VGID          string `json:"vgid"`
	SystemVersion struct {
		ProductVersion      string `json:"ProductVersion"`
		ProductBuildVersion string `json:"ProductBuildVersion"`
	} `json:"system_version"`
	ManifestInfo struct {
		DeviceClass string     `json:"device_class"`
		BoardID     flexUint32 `json:"board_id"`
		ChipID      flexUint32 `json:"chip_id"`
		BuildNumber string     `json:"build_number"`
	} `json:"manifest_info"`
}

// ParseStubInfo parses asahi/stub_info.json bytes.
func ParseStubInfo(data []byte) (*StubInfo, error) {
	var info StubInfo
	if err := json.Unmarshal(data, &info); err != nil {
		return nil, fmt.Errorf("parse stub_info.json: %w", err)
	}
	info.VGID = strings.ToUpper(strings.TrimSpace(info.VGID))
	info.ManifestInfo.DeviceClass = strings.ToLower(strings.TrimSpace(info.ManifestInfo.DeviceClass))
	if !reUUID.MatchString(info.VGID) {
		return nil, fmt.Errorf("stub_info.json: invalid or missing vgid %q", info.VGID)
	}
	return &info, nil
}

// ReadStubInfo loads <espMount>/asahi/stub_info.json.
func ReadStubInfo(espMount string) (*StubInfo, error) {
	b, err := os.ReadFile(filepath.Join(espMount, "asahi", "stub_info.json"))
	if err != nil {
		return nil, err
	}
	return ParseStubInfo(b)
}

// UsesExecuteWindow reports whether chipID confines kernel-mode code to a
// hardware execute window (M4, A18 Pro, M5 and later). Ported from
// omarchy_chip.py (0x8130..0x8FFF and 0x6040..0x6FFF).
func UsesExecuteWindow(chipID uint32) bool {
	return (chipID >= 0x8130 && chipID <= 0x8FFF) || (chipID >= 0x6040 && chipID <= 0x6FFF)
}

// ChipIDFromCompatible extracts the Apple SoC chip ID from NUL-separated
// /proc/device-tree/compatible bytes, returning 0 if not present.
func ChipIDFromCompatible(compatible []byte) uint32 {
	for _, entry := range strings.Split(string(compatible), "\x00") {
		m := reCompatChipID.FindStringSubmatch(strings.TrimSpace(entry))
		if m == nil {
			continue
		}
		v, err := strconv.ParseUint(m[1], 16, 32)
		if err == nil {
			return uint32(v)
		}
	}
	return 0
}

// Stage1ModeForChip returns the Stage 1 format for a given chip ID.
func Stage1ModeForChip(chipID uint32) string {
	if UsesExecuteWindow(chipID) {
		return Stage1ModeMachO
	}
	return Stage1ModeRaw
}

// ABSetupOptions configures `lab-agent ab-setup`.
type ABSetupOptions struct {
	ConfigPath   string
	ESPPartUUID  string
	BootPartUUID string
	RootPartUUID string
	SlotAIndex   string
	SlotBIndex   string
	Stage1Mode   string
	Bless        string
	RootDir      string // "/" except in unit tests
	Log          func(string, ...any)

	// Optional injectable hooks for unit tests (nil uses real Linux commands).
	ListVolumes   func(ctx context.Context) ([]blessVolume, error)
	ListParts     func(ctx context.Context) ([]lsblkDevice, error)
	ReadSlotAStub func() (*StubInfo, error)
	ReadStub      func(ctx context.Context, partUUID string) (*StubInfo, error)
}

type lsblkOutput struct {
	BlockDevices []lsblkDevice `json:"blockdevices"`
}

type lsblkDevice struct {
	Name        string        `json:"name"`
	Path        string        `json:"path"`
	PKName      string        `json:"pkname,omitempty"`
	PartUUID    string        `json:"partuuid"`
	PartType    string        `json:"parttype"`
	FSType      string        `json:"fstype"`
	Label       string        `json:"label"`
	UUID        string        `json:"uuid"`
	MountPoint  string        `json:"mountpoint,omitempty"`
	MountPoints []string      `json:"mountpoints,omitempty"`
	Size        int64         `json:"size"`
	Children    []lsblkDevice `json:"children,omitempty"`
}

func (d lsblkDevice) allMountPoints() []string {
	var out []string
	if d.MountPoint != "" {
		out = append(out, d.MountPoint)
	}
	for _, mp := range d.MountPoints {
		if mp != "" {
			out = append(out, mp)
		}
	}
	return out
}

func (d lsblkDevice) hasMountPoint(target string) bool {
	for _, mp := range d.allMountPoints() {
		if mp == target {
			return true
		}
	}
	return false
}

const (
	gptTypeEFI   = "c12a7328-f81f-11d2-ba4b-00a0c93ec93b"
	gptTypeLinux = "0fc63daf-8483-4772-8e79-3d69d8477de4"
)

// SetupAB discovers (or validates explicitly supplied) Slot B partitions and
// asahi-bless indices, checks that Slot A is the persistent default and none
// of Slot B is mounted, and writes /etc/maclab/ab.json.
func SetupAB(ctx context.Context, o ABSetupOptions) (*ABConfig, error) {
	say := o.Log
	if say == nil {
		say = func(string, ...any) {}
	}
	cfgPath := o.ConfigPath
	if cfgPath == "" {
		cfgPath = ABConfigPath
	}
	bless := o.Bless
	if bless == "" {
		bless = "asahi-bless"
	}

	// 1. Inspect asahi-bless volumes and verify Slot A is starred default.
	var vols []blessVolume
	if o.ListVolumes != nil {
		var err error
		vols, err = o.ListVolumes(ctx)
		if err != nil {
			return nil, err
		}
	} else {
		out, err := exec.CommandContext(ctx, bless, "--list-volumes").Output()
		if err != nil {
			return nil, fmt.Errorf("asahi-bless --list-volumes: %w", err)
		}
		vols = parseVolumes(string(out))
	}
	slotAIdx, slotBIdx, slotAName, slotBName, err := selectABVolumes(vols, o.SlotAIndex, o.SlotBIndex)
	if err != nil {
		return nil, err
	}
	say("asahi-bless: Slot A default index=%s (%q), Slot B index=%s (%q)", slotAIdx, slotAName, slotBIdx, slotBName)

	// 2. Inspect block devices, verify Slot A is isolated from stock Omarchy UUIDs,
	//    and locate Slot A mounts.
	var devs []lsblkDevice
	if o.ListParts != nil {
		devs, err = o.ListParts(ctx)
	} else {
		devs, err = listBlockPartitions(ctx)
	}
	if err != nil {
		return nil, err
	}
	rootDir := o.RootDir
	if rootDir == "" {
		rootDir = "/"
	}
	if iso := inspectSlotAFromParts(rootDir, devs); !iso.Isolated() {
		return nil, fmt.Errorf("Slot A is not isolated from stock Omarchy UUIDs (%s); run `sudo lab-agent ab-prep --apply` first", strings.Join(iso.Problems, "; "))
	}
	slotAESP, slotABoot, slotARoot := detectSlotAPartUUIDs(devs)
	var slotAStub *StubInfo
	if o.ReadSlotAStub != nil {
		slotAStub, _ = o.ReadSlotAStub()
	} else {
		slotAStub, _ = ReadStubInfo("/boot/efi")
	}

	espUUID := strings.ToLower(strings.TrimSpace(o.ESPPartUUID))
	bootUUID := strings.ToLower(strings.TrimSpace(o.BootPartUUID))
	rootUUID := strings.ToLower(strings.TrimSpace(o.RootPartUUID))

	var slotBStub *StubInfo
	if espUUID == "" || bootUUID == "" || rootUUID == "" {
		dESP, dBoot, dRoot, dStub, derr := discoverSlotBPartitions(ctx, devs, slotAESP, slotABoot, slotARoot, slotAStub, o.ReadStub)
		if derr != nil {
			return nil, derr
		}
		if espUUID == "" {
			espUUID = dESP
		}
		if bootUUID == "" {
			bootUUID = dBoot
		}
		if rootUUID == "" {
			rootUUID = dRoot
		}
		slotBStub = dStub
	}

	// Verify all three Slot B partitions exist, have expected GPT partition
	// types (never APFS or recovery), and are NOT mounted.
	for _, want := range []struct {
		label    string
		partUUID string
		partType string
	}{
		{"ESP", espUUID, gptTypeEFI},
		{"Boot", bootUUID, gptTypeLinux},
		{"Root", rootUUID, gptTypeLinux},
	} {
		dev, ok := findPartitionByPartUUID(devs, want.partUUID)
		if !ok {
			return nil, fmt.Errorf("Slot B %s PARTUUID %s not found in lsblk", want.label, want.partUUID)
		}
		if err := validateSlotBPartType(want.label, want.partUUID, dev.PartType, want.partType); err != nil {
			return nil, err
		}
		if partitionHasMount(dev) {
			return nil, fmt.Errorf("Slot B %s (%s, PARTUUID %s) is currently mounted; refuse to bind a mounted partition", want.label, dev.Path, want.partUUID)
		}
	}

	// Read Slot B's stub_info.json if not already read during discovery.
	if slotBStub == nil {
		var stub *StubInfo
		var rerr error
		if o.ReadStub != nil {
			stub, rerr = o.ReadStub(ctx, espUUID)
		} else {
			stub, rerr = readStubInfoFromPartUUID(ctx, espUUID)
		}
		if rerr != nil {
			return nil, fmt.Errorf("read Slot B ESP stub_info.json (%s): %w", espUUID, rerr)
		}
		slotBStub = stub
	}
	if slotAStub != nil && strings.EqualFold(slotAStub.VGID, slotBStub.VGID) {
		return nil, fmt.Errorf("Slot B stub VGID (%s) matches Slot A's /boot/efi/asahi/stub_info.json; refusing to bind Slot A as Slot B", slotBStub.VGID)
	}

	chipID := uint32(slotBStub.ManifestInfo.ChipID)
	if chipID == 0 {
		if compat, rerr := os.ReadFile("/proc/device-tree/compatible"); rerr == nil {
			chipID = ChipIDFromCompatible(compat)
		}
	}
	stage1 := strings.ToLower(strings.TrimSpace(o.Stage1Mode))
	if stage1 == "" {
		stage1 = Stage1ModeForChip(chipID)
	}

	cfg := &ABConfig{
		Version:           1,
		SlotAIndex:        slotAIdx,
		SlotBIndex:        slotBIdx,
		SlotAName:         slotAName,
		SlotBName:         slotBName,
		StubVGID:          slotBStub.VGID,
		DeviceClass:       slotBStub.ManifestInfo.DeviceClass,
		ChipID:            chipID,
		Stage1Mode:        stage1,
		ESPPartUUID:       espUUID,
		BootPartUUID:      bootUUID,
		RootPartUUID:      rootUUID,
		SlotAESPPartUUID:  slotAESP,
		SlotABootPartUUID: slotABoot,
		SlotARootPartUUID: slotARoot,
	}
	if err := SaveABConfig(cfgPath, cfg); err != nil {
		return nil, err
	}
	say("wrote %s (device=%s chip=0x%x stage1=%s stub=%s vgid=%s)",
		cfgPath, cfg.DeviceClass, cfg.ChipID, cfg.Stage1Mode, slotBStub.SystemVersion.ProductVersion, cfg.StubVGID)
	say("  Slot B ESP : %s", cfg.ESPPartUUID)
	say("  Slot B Boot: %s", cfg.BootPartUUID)
	say("  Slot B Root: %s", cfg.RootPartUUID)
	return cfg, nil
}

func validateSlotBPartType(label, partUUID, gotType, wantType string) error {
	got := strings.ToLower(strings.TrimSpace(gotType))
	if !strings.EqualFold(got, wantType) {
		return fmt.Errorf("Slot B %s (PARTUUID %s) has GPT parttype %q, want %s (refusing non-Linux/non-EFI partition)", label, partUUID, got, wantType)
	}
	return nil
}

// selectABVolumes validates Slot A (must be the starred persistent Linux default)
// and selects Slot B (non-default Linux volume).
func selectABVolumes(vs []blessVolume, wantA, wantB string) (slotA, slotB, slotAName, slotBName string, err error) {
	var def *blessVolume
	var otherLinux []blessVolume
	byIdx := map[string]blessVolume{}
	for i := range vs {
		v := vs[i]
		byIdx[v.Index] = v
		if v.Default {
			def = &vs[i]
		} else if linuxVolume(v.Name) {
			otherLinux = append(otherLinux, v)
		}
	}
	if def == nil || !linuxVolume(def.Name) {
		return "", "", "", "", fmt.Errorf("persistent default boot volume is not Linux (%+v): Slot A must be starred default", vs)
	}
	if wantA != "" && wantA != def.Index {
		return "", "", "", "", fmt.Errorf("requested Slot A index %s is not the persistent default (default is %s: %q)", wantA, def.Index, def.Name)
	}
	slotA, slotAName = def.Index, def.Name

	if wantB != "" {
		v, ok := byIdx[wantB]
		if !ok {
			return "", "", "", "", fmt.Errorf("requested Slot B index %s not found in asahi-bless --list-volumes (%+v)", wantB, vs)
		}
		if v.Default {
			return "", "", "", "", fmt.Errorf("requested Slot B index %s is the persistent default volume; refusing", wantB)
		}
		if !linuxVolume(v.Name) {
			return "", "", "", "", fmt.Errorf("requested Slot B index %s (%q) does not look like a Linux/Omarchy volume", wantB, v.Name)
		}
		return slotA, v.Index, slotAName, v.Name, nil
	}

	switch len(otherLinux) {
	case 0:
		return "", "", "", "", fmt.Errorf("no second Linux/Omarchy volume found in asahi-bless --list-volumes (%+v)", vs)
	case 1:
		return slotA, otherLinux[0].Index, slotAName, otherLinux[0].Name, nil
	default:
		return "", "", "", "", fmt.Errorf("multiple candidate Slot B Linux volumes (%+v): pass --slot-b-index", otherLinux)
	}
}

func listBlockPartitions(ctx context.Context) ([]lsblkDevice, error) {
	out, err := exec.CommandContext(ctx, "lsblk", "-J", "-b", "-o", "NAME,PATH,PKNAME,PARTUUID,PARTTYPE,FSTYPE,LABEL,UUID,MOUNTPOINTS,SIZE").Output()
	if err != nil {
		return nil, fmt.Errorf("lsblk: %w", err)
	}
	var parsed lsblkOutput
	if err := json.Unmarshal(out, &parsed); err != nil {
		return nil, fmt.Errorf("parse lsblk JSON: %w", err)
	}
	var parts []lsblkDevice
	var walk func(devs []lsblkDevice, parent string)
	walk = func(devs []lsblkDevice, parent string) {
		for _, d := range devs {
			pk := d.PKName
			if pk == "" {
				pk = parent
			}
			if d.PartUUID != "" {
				d.PKName = pk
				parts = append(parts, d)
			}
			nextParent := d.Name
			if parent != "" {
				nextParent = parent
			}
			walk(d.Children, nextParent)
		}
	}
	walk(parsed.BlockDevices, "")
	return parts, nil
}

func detectSlotAPartUUIDs(parts []lsblkDevice) (esp, boot, root string) {
	var hasMount func(d lsblkDevice, target string) bool
	hasMount = func(d lsblkDevice, target string) bool {
		if d.hasMountPoint(target) {
			return true
		}
		for _, c := range d.Children {
			if hasMount(c, target) {
				return true
			}
		}
		return false
	}
	for _, p := range parts {
		pu := strings.ToLower(p.PartUUID)
		if hasMount(p, "/boot/efi") {
			esp = pu
		}
		if hasMount(p, "/boot") {
			boot = pu
		}
		if hasMount(p, "/") {
			root = pu
		}
	}
	return esp, boot, root
}

func findPartitionByPartUUID(parts []lsblkDevice, partUUID string) (lsblkDevice, bool) {
	want := strings.ToLower(strings.TrimSpace(partUUID))
	for _, p := range parts {
		if strings.EqualFold(p.PartUUID, want) {
			return p, true
		}
	}
	return lsblkDevice{}, false
}

func partitionHasMount(d lsblkDevice) bool {
	if len(d.allMountPoints()) > 0 {
		return true
	}
	for _, c := range d.Children {
		if partitionHasMount(c) {
			return true
		}
	}
	return false
}

func discoverSlotBPartitions(ctx context.Context, parts []lsblkDevice, slotAESP, slotABoot, slotARoot string, slotAStub *StubInfo, readStub func(context.Context, string) (*StubInfo, error)) (esp, boot, root string, stub *StubInfo, err error) {
	if readStub == nil {
		readStub = readStubInfoFromPartUUID
	}
	// Find an unmounted EFI partition containing asahi/stub_info.json whose vgid
	// differs from Slot A, followed by unmounted Linux Boot (ext4 ~1-4 GiB) and
	// Root (btrfs >= 20 GiB) partitions on the SAME disk.
	var espIdx = -1
	var espCandidates []int
	for i, p := range parts {
		pu := strings.ToLower(p.PartUUID)
		if pu == slotAESP || partitionHasMount(p) {
			continue
		}
		if !strings.EqualFold(p.PartType, gptTypeEFI) {
			continue
		}
		s, rerr := readStub(ctx, pu)
		if rerr != nil {
			continue
		}
		if slotAStub != nil && strings.EqualFold(slotAStub.VGID, s.VGID) {
			continue
		}
		espCandidates = append(espCandidates, i)
		stub = s
	}
	if len(espCandidates) == 0 {
		return "", "", "", nil, errors.New("could not find an unmounted Slot B EFI partition with asahi/stub_info.json (pass --esp-partuuid, --boot-partuuid, --root-partuuid)")
	}
	if len(espCandidates) > 1 {
		return "", "", "", nil, fmt.Errorf("found %d candidate unmounted Slot B EFI partitions; specify --esp-partuuid, --boot-partuuid, --root-partuuid explicitly", len(espCandidates))
	}
	espIdx = espCandidates[0]
	esp = strings.ToLower(parts[espIdx].PartUUID)
	espDisk := strings.ToLower(strings.TrimSpace(parts[espIdx].PKName))
	if espDisk == "" {
		return "", "", "", nil, fmt.Errorf("Slot B ESP %s has unknown parent disk (PKNAME); pass --esp-partuuid, --boot-partuuid, and --root-partuuid explicitly", esp)
	}

	// Require the standard contiguous Asahi/Omarchy layout immediately following
	// Slot B's ESP on the SAME parent disk: [ESP, Boot, Root]. Never skip over
	// mounted, missing, or non-Linux partitions to grab an unrelated partition.
	if espIdx+2 >= len(parts) {
		return "", "", "", nil, fmt.Errorf("found Slot B ESP %s but expected contiguous Boot and Root partitions immediately after it on %s; pass --boot-partuuid and --root-partuuid", esp, espDisk)
	}
	pBoot, pRoot := parts[espIdx+1], parts[espIdx+2]
	if !strings.EqualFold(strings.TrimSpace(pBoot.PKName), espDisk) || !strings.EqualFold(strings.TrimSpace(pRoot.PKName), espDisk) {
		return "", "", "", nil, fmt.Errorf("partitions after Slot B ESP %s are not on the same disk (%s); pass --boot-partuuid and --root-partuuid", esp, espDisk)
	}
	bootPU := strings.ToLower(pBoot.PartUUID)
	rootPU := strings.ToLower(pRoot.PartUUID)
	for _, check := range []struct {
		label string
		p     lsblkDevice
		pu    string
	}{
		{"Boot", pBoot, bootPU},
		{"Root", pRoot, rootPU},
	} {
		if check.pu == slotAESP || check.pu == slotABoot || check.pu == slotARoot || partitionHasMount(check.p) {
			return "", "", "", nil, fmt.Errorf("partition immediately after Slot B ESP %s (%s, %s) is mounted or belongs to Slot A; pass --boot-partuuid and --root-partuuid", esp, check.label, check.pu)
		}
		if !strings.EqualFold(check.p.PartType, gptTypeLinux) {
			return "", "", "", nil, fmt.Errorf("partition immediately after Slot B ESP %s (%s, %s) has non-Linux GPT type %q; pass --boot-partuuid and --root-partuuid", esp, check.label, check.pu, check.p.PartType)
		}
	}
	isBoot := pBoot.FSType == "ext4" || strings.EqualFold(pBoot.Label, "OMARCHY_BOOT") || (pBoot.Size >= 512<<20 && pBoot.Size <= 8<<30)
	isRoot := pRoot.FSType == "btrfs" || strings.EqualFold(pRoot.Label, "OMARCHY_ROOT") || pRoot.Size >= 16<<30
	if !isBoot || !isRoot {
		return "", "", "", nil, fmt.Errorf("partitions immediately after Slot B ESP %s do not match expected Boot (ext4/512MiB-8GiB) + Root (btrfs/>=16GiB) layout; pass --boot-partuuid and --root-partuuid", esp)
	}
	return esp, bootPU, rootPU, stub, nil
}

func readStubInfoFromPartUUID(ctx context.Context, partUUID string) (*StubInfo, error) {
	mnt, err := os.MkdirTemp("", "maclab-ab-esp-ro-")
	if err != nil {
		return nil, err
	}
	dev := "/dev/disk/by-partuuid/" + strings.ToLower(partUUID)
	if out, err := exec.CommandContext(ctx, "mount", "-o", "ro", dev, mnt).CombinedOutput(); err != nil {
		_ = os.Remove(mnt)
		return nil, fmt.Errorf("mount -o ro %s: %v: %s", dev, err, strings.TrimSpace(string(out)))
	}
	defer func() {
		if exec.Command("umount", mnt).Run() == nil {
			_ = os.Remove(mnt)
		}
	}()
	return ReadStubInfo(mnt)
}
