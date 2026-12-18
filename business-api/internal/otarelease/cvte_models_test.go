package otarelease

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestCVTEModelBinding(t *testing.T) {
	for _, tc := range []struct {
		file, version, header string
		size                  int
	}{
		{"2", "1.0.8-cvte2", "18be67840001f8000300105c0600010049564d48324b55417803", 227840},
		{"3", "1.2.3-cvte3", "18be67840001f800030040c00100010049564d48334b5541e003", 254464},
		{"12", "5.1.29-cvte12", "18be67840001f800030040c00400010049564831324b5541e003", 254464},
	} {
		t.Run(tc.file, func(t *testing.T) {
			data := make([]byte, tc.size)
			h, _ := hex.DecodeString(tc.header)
			copy(data, h)
			if dir := os.Getenv("CVTE_FIXTURES"); dir != "" {
				var err error
				data, err = os.ReadFile(filepath.Join(dir, tc.file+".bin"))
				if err != nil || len(data) != tc.size || hex.EncodeToString(data[:26]) != tc.header {
					t.Fatal("unexpected fixture", err)
				}
			}
			dir := t.TempDir()
			req := Request{Filename: "test.bin", Manifest: Manifest{Target: "dsp", Version: tc.version, Size: int64(len(data)), SecurityVersion: 1}}
			check := func() error {
				if err := os.WriteFile(filepath.Join(dir, req.Filename), data, 0600); err != nil {
					t.Fatal(err)
				}
				req.SHA256 = fmt.Sprintf("%x", sha256.Sum256(data))
				return req.CheckFile(dir, PublicKey())
			}
			if !CVTEVersion(tc.version) || check() != nil {
				t.Fatal("matching image rejected")
			}
			for _, off := range []int{0, 4, 6, 8, 10, 12, 14, 16, 23, 24} {
				data[off] ^= 1
				if check() == nil {
					t.Fatalf("accepted corrupt field %d", off)
				}
				data[off] ^= 1
			}
			for _, bad := range []string{"1.0.8-cvte2", "1.2.3-cvte3", "5.1.29-cvte12", "1.1.9-1.1.18-cvte6p", "0.0.0-cvte2", "1.2.256-cvte3", "1.2.3-1.2.4-cvte12", "1.2.3-cvte4"} {
				req.Version = bad
				if bad != tc.version && check() == nil {
					t.Fatal("accepted", bad)
				}
			}
		})
	}
}
