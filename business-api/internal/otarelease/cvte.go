package otarelease

import (
	"encoding/binary"
	"regexp"
	"strconv"
	"strings"
)

const MaxCVTEBytes = 512 * 1024

// The model is not a separate field in the V1 signature. Bind it to the
// signed suffix, and check the type and eight-byte product ID again at signing.
type cvteProfile struct {
	model, suffix, product string
	kind                   int64
	versions               int
}

var cvteProfiles = [...]cvteProfile{
	{"PWR2KH12H1", "cvte2", "IVMH2KUA", 6, 1},
	{"3KU", "cvte3", "IVMH3KUA", 1, 1},
	{"6KU", "cvte6p", "IVMH6KUB", 3, 2},
	{"12KU", "cvte12", "IVH12KUA", 4, 1},
}

func CVTESuffix(model string) string {
	if model == "2KU" {
		model = "PWR2KH12H1"
	}
	for _, p := range cvteProfiles {
		if model == p.model {
			return p.suffix
		}
	}
	return ""
}

func CVTEMatches(model, target, v string) bool {
	return target == "dsp" && CVTEVersion(v) && strings.HasSuffix(v, "-"+CVTESuffix(model))
}

func CVTEVersion(v string) bool {
	if len(v) > 31 {
		return false
	}
	parts := strings.Split(v, "-")
	count := 0
	for _, p := range cvteProfiles {
		if parts[len(parts)-1] == p.suffix {
			count = p.versions
			break
		}
	}
	if count == 0 || len(parts) != count+1 {
		return false
	}
	for _, part := range parts[:count] {
		fields := strings.Split(part, ".")
		if len(fields) != 3 || part == "0.0.0" {
			return false
		}
		for _, field := range fields {
			n, err := strconv.ParseUint(field, 10, 8)
			if err != nil || strconv.FormatUint(n, 10) != field {
				return false
			}
		}
	}
	return true
}

func CVTEImageSuffix(h []byte, size int64) string {
	if len(h) < 26 || size < 768 || size > MaxCVTEBytes {
		return ""
	}
	word := func(i int) int64 { return int64(binary.LittleEndian.Uint16(h[i:])) }
	code := word(8)<<16 | word(10)
	if word(0) != 0xbe18 || word(4) != 256 || word(6) != 248 || word(14) != 1 ||
		code == 0 || code%4 != 0 || (code+247)/248 != word(24) || (word(24)+2)*256 != size {
		return ""
	}
	for _, p := range cvteProfiles {
		if word(12) == p.kind && string(h[16:24]) == p.product {
			return p.suffix
		}
	}
	return ""
}

func (m Manifest) Signable() bool {
	return m.Panel() || (m.Target == "dsp" && CVTEVersion(m.Version) &&
		m.Size >= 768 && m.Size <= MaxCVTEBytes && m.Size%256 == 0 &&
		digest.MatchString(m.SHA256) && m.SecurityVersion > 0)
}

var unified = regexp.MustCompile(`^([0-9]+)\.([0-9]+)\.([0-9]+)-modbus-unified$`)

func CVTECapable(version, target string) bool {
	if !CVTEVersion(target) {
		return false
	}
	minPatch := uint64(76)
	if strings.HasSuffix(target, "-cvte6p") {
		minPatch = 45
	}
	parts := unified.FindStringSubmatch(version)
	if len(parts) != 4 {
		return false
	}
	var numbers [3]uint64
	for i, s := range parts[1:] {
		n, err := strconv.ParseUint(s, 10, 16)
		if err != nil {
			return false
		}
		numbers[i] = n
	}
	return numbers[0] > 0 || numbers[1] > 6 || (numbers[1] == 6 && numbers[2] >= minPatch)
}
