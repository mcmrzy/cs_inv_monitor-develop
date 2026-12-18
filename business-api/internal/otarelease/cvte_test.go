package otarelease

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestCVTERelease(t *testing.T) {
	const version = "1.1.9-1.1.18-cvte6p"
	for _, s := range []string{"1.1.9", "1.1.9-1.1.256-cvte6p", "1.1.9-0.0.0-cvte6p", "01.1.9-1.1.18-cvte6p", "1.1.9-1.1.18-cvte6k"} {
		if CVTEVersion(s) {
			t.Fatal(s)
		}
	}
	for _, s := range []string{"0.6.44-modbus-unified", "0.6.45-modbus-full", "0.6.45-modbus-unified-test", ""} {
		if CVTECapable(s, version) {
			t.Fatal(s)
		}
	}
	if !CVTECapable("0.6.45-modbus-unified", version) || !CVTECapable("0.7.0-modbus-unified", version) ||
		!Required("dsp", version) || Required("dsp", "1.2.3") {
		t.Fatal("wrong release policy")
	}
	data := make([]byte, 254464)
	header, _ := hex.DecodeString("18be67840001f800030040c00300010049564d48364b5542e003")
	copy(data, header)
	if path := os.Getenv("CVTE_TEST_BIN"); path != "" {
		var err error
		data, err = os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if fmt.Sprintf("%x", sha256.Sum256(data)) != "832693bb563f4e3ca674999eb911b8fc981c4c355e50a10d478aa862954fe2d4" {
			t.Fatal("unexpected test file")
		}
	}
	dir := t.TempDir()
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	req := Request{Manifest: Manifest{Target: "dsp", Version: version, Size: int64(len(data)), SecurityVersion: 1}, Filename: "test.bin"}
	check := func() error {
		if err := os.WriteFile(filepath.Join(dir, req.Filename), data, 0600); err != nil {
			t.Fatal(err)
		}
		req.SHA256 = fmt.Sprintf("%x", sha256.Sum256(data))
		return req.CheckFile(dir, pub)
	}
	if err := check(); err != nil {
		t.Fatal(err)
	}
	sig := base64.StdEncoding.EncodeToString(ed25519.Sign(priv, req.Message()))
	if !req.Verify(pub, sig) {
		t.Fatal("valid signature rejected")
	}
	req.Version = "1.1.9-1.1.19-cvte6p"
	if req.Verify(pub, sig) {
		t.Fatal("secondary version substitution")
	}
	req.Target = "esp"
	if check() == nil {
		t.Fatal("wrong target")
	}
	req.Target = "dsp"
	for _, offset := range []int{0, 4, 6, 8, 10, 12, 14, 16, 24} {
		data[offset] ^= 1
		if check() == nil {
			t.Fatalf("accepted damaged header at %d", offset)
		}
		data[offset] ^= 1
	}
	if CVTEImageSuffix(data, 254463) != "" || CVTEImageSuffix(data[:25], 254464) != "" {
		t.Fatal("truncated image")
	}
}
