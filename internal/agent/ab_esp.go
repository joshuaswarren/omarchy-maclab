package agent

import (
	"fmt"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/omacom/omarchy-maclab/internal/api"
)

const (
	espSourcePrefix       = "esp/"
	espStage2Member       = "esp/m1n1/boot.bin"
	espMachOStage1Member  = "esp/aurora/stage1.macho"
	espCommonStage1Member = "esp/aurora/stage1.bin"
	espConfinedStage2Rel  = "m1n1/boot-ctxr.bin"
	maxConfinedStage2Size = 16 << 20 // 16 MiB execute-window slot
)

var (
	reConfinedStage2Member = regexp.MustCompile(`^esp/m1n1/boot-ctxr(?:-[jk][0-9]+[a-z]*)?\.bin$`)
	reBoardStage1Member    = regexp.MustCompile(`^esp/aurora/stage1(?:-[jk][0-9]+[a-z]*)?\.bin$`)
	preMachOStage2ByClass  = map[string]string{
		"j700ap": "esp/m1n1/boot-j700.bin",
	}
	// Boards that retain their qualified raw Stage 1 even if a payload also
	// ships stage1.macho (matches BOARD_STAGE1 in omarchy_asahi.py).
	qualifiedRawStage1Classes = map[string]bool{
		"j613ap": true,
		"j615ap": true,
	}
)

// ComputeESPLayout maps zip members under "esp/" to their destination relative
// paths on Slot B's ESP. Members omitted from the returned map are dropped.
//
// This mirrors esp_board_layout() and confined_stage1() in omarchy_asahi.py:
//   - Execute-window chips (M4, A18 Pro, M5+ / stage1Mode=="macho") install
//     esp/m1n1/boot-ctxr-<board>.bin (or esp/m1n1/boot-ctxr.bin) at
//     m1n1/boot-ctxr.bin and verify its size is 1..16 MiB.
//   - Neo (j700ap) on a pre-Mach-O image (no esp/aurora/stage1.macho) installs
//     esp/m1n1/boot-j700.bin as m1n1/boot.bin.
//   - All other ESPs drop esp/aurora/stage1*, boot-ctxr*.bin, and boot-j700.bin.
func ComputeESPLayout(deviceClass string, chipID uint32, stage1Mode string, members []string, memberSizes map[string]int64) (map[string]string, error) {
	devClass := strings.ToLower(strings.TrimSpace(deviceClass))
	mode := strings.ToLower(strings.TrimSpace(stage1Mode))
	if mode != Stage1ModeRaw && mode != Stage1ModeMachO {
		return nil, fmt.Errorf("invalid stage1 mode %q", stage1Mode)
	}

	memberSet := make(map[string]bool, len(members))
	for _, raw := range members {
		m := path.Clean(strings.TrimPrefix(raw, "./"))
		if !strings.HasPrefix(m, espSourcePrefix) || m == espSourcePrefix {
			continue
		}
		if strings.Contains(m, "..") {
			return nil, fmt.Errorf("unsafe ESP zip member %q", raw)
		}
		memberSet[m] = true
	}

	hasMachO := memberSet[espMachOStage1Member]
	wantConfined := mode == Stage1ModeMachO || (UsesExecuteWindow(chipID) && !qualifiedRawStage1Classes[devClass] && hasMachO)

	var confinedMember string
	if wantConfined {
		if !hasMachO {
			return nil, fmt.Errorf("image lacks %s required for %s (stage1=%s)", espMachOStage1Member, devClass, mode)
		}
		board := strings.TrimSuffix(devClass, "ap")
		own := espSourcePrefix + "m1n1/boot-ctxr-" + board + ".bin"
		shared := espSourcePrefix + espConfinedStage2Rel
		switch {
		case memberSet[own]:
			confinedMember = own
		case memberSet[shared]:
			confinedMember = shared
		default:
			return nil, fmt.Errorf("image lacks %s (or %s) for execute-window Mac %s", own, shared, devClass)
		}
		if memberSizes != nil {
			sz, ok := memberSizes[confinedMember]
			if !ok {
				return nil, fmt.Errorf("missing size for %s", confinedMember)
			}
			if sz < 1 || sz > maxConfinedStage2Size {
				return nil, fmt.Errorf("%s size %d bytes outside valid confined Stage 2 range (1..%d)", confinedMember, sz, maxConfinedStage2Size)
			}
		}
	}

	var ownRawStage2 string
	if !hasMachO {
		if candidate, ok := preMachOStage2ByClass[devClass]; ok {
			if !memberSet[candidate] {
				return nil, fmt.Errorf("image lacks %s for %s", candidate, devClass)
			}
			ownRawStage2 = candidate
		}
	}

	preMachOStage2Values := map[string]bool{}
	for _, v := range preMachOStage2ByClass {
		preMachOStage2Values[v] = true
	}

	layout := make(map[string]string, len(memberSet))
	for m := range memberSet {
		switch {
		case ownRawStage2 != "" && m == ownRawStage2:
			layout[m] = strings.TrimPrefix(espStage2Member, espSourcePrefix)
		case confinedMember != "" && m == confinedMember:
			layout[m] = espConfinedStage2Rel
		case m == espMachOStage1Member || reConfinedStage2Member.MatchString(m):
			continue
		case m == espCommonStage1Member || reBoardStage1Member.MatchString(m):
			continue
		case preMachOStage2Values[m]:
			continue
		case ownRawStage2 != "" && m == espStage2Member:
			continue
		default:
			layout[m] = strings.TrimPrefix(m, espSourcePrefix)
		}
	}

	if !wantConfined {
		hasBootBin := false
		for _, dst := range layout {
			if dst == "m1n1/boot.bin" {
				hasBootBin = true
				break
			}
		}
		if !hasBootBin {
			return nil, fmt.Errorf("image ESP layout produced no m1n1/boot.bin for %s", devClass)
		}
	}
	return layout, nil
}

// RenderInstallConf renders the exact omarchy/install.conf contract required
// by omarchy-mac-encrypt and omarchy-mac-first-boot.
func RenderInstallConf(lane string) (string, error) {
	if !api.ValidLane(lane) {
		return "", fmt.Errorf("invalid Omarchy lane %q (want stable, rc, or edge)", lane)
	}
	return fmt.Sprintf("format=1\nencrypt=0\nlane=%s\n", lane), nil
}

// InjectWatchdogCmdline updates every `cmdline:` line in Slot B's limine.conf
// to append `panic=10`, `watchdog.open_timeout=<N>`, and
// `systemd.watchdog_sec=0` (replacing any prior value of those keys) without
// modifying any UKI binary or its hash.
func InjectWatchdogCmdline(limineConf string, openTimeoutSec int) (string, error) {
	if openTimeoutSec <= 0 {
		openTimeoutSec = 180
	}
	lines := strings.Split(limineConf, "\n")
	patched := 0
	for i, line := range lines {
		trimmed := strings.TrimLeft(line, " \t")
		if !strings.HasPrefix(trimmed, "cmdline:") {
			continue
		}
		indent := line[:len(line)-len(trimmed)]
		val := strings.TrimSpace(strings.TrimPrefix(trimmed, "cmdline:"))
		fields := strings.Fields(val)
		filtered := make([]string, 0, len(fields)+3)
		for _, f := range fields {
			k, _, _ := strings.Cut(f, "=")
			if k == "panic" || k == "watchdog.open_timeout" || k == "systemd.watchdog_sec" {
				continue
			}
			filtered = append(filtered, f)
		}
		filtered = append(filtered,
			"panic=10",
			"watchdog.open_timeout="+strconv.Itoa(openTimeoutSec),
			"systemd.watchdog_sec=0",
		)
		lines[i] = indent + "cmdline: " + strings.Join(filtered, " ")
		patched++
	}
	if patched == 0 {
		return "", fmt.Errorf("limine.conf has no cmdline: entry to patch")
	}
	return strings.Join(lines, "\n"), nil
}

// CheckStubCompatibility checks Slot B's installed stub firmware version and
// Stage 1 mode against the payload's supported_fw list and zip members.
// When forceStub is false, mismatches return an actionable error directing a
// 1TR Recovery stub refresh; when forceStub is true, mismatches return a
// non-empty warning and nil error.
func CheckStubCompatibility(stub *StubInfo, stage1Mode string, supportedFW []string, zipMembers []string, forceStub bool) (warning string, err error) {
	var problems []string
	if stub == nil {
		problems = append(problems, "Slot B stub_info.json is missing")
	} else {
		ver := strings.TrimSpace(stub.SystemVersion.ProductVersion)
		if len(supportedFW) > 0 && ver != "" && !slices.Contains(supportedFW, ver) {
			problems = append(problems, fmt.Sprintf("Slot B stub macOS %s is not in payload supported_fw %v (refresh Slot B's stub in 1TR Recovery, or pass --force-stub)", ver, supportedFW))
		}
	}

	hasMachO := false
	for _, m := range zipMembers {
		if path.Clean(strings.TrimPrefix(m, "./")) == espMachOStage1Member {
			hasMachO = true
			break
		}
	}
	if stage1Mode == Stage1ModeMachO && !hasMachO {
		problems = append(problems, fmt.Sprintf("Slot B is bound for %s Stage 1, but payload lacks %s", Stage1ModeMachO, espMachOStage1Member))
	}

	if len(problems) == 0 {
		return "", nil
	}
	msg := strings.Join(problems, "; ")
	if forceStub {
		return "stub compatibility check bypassed (--force-stub): " + msg, nil
	}
	return "", fmt.Errorf("stub compatibility refused: %s", msg)
}
