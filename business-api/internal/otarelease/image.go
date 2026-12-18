package otarelease

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"regexp"
	"strings"
)

var (
	fileName = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,240}\.[bB][iI][nN]$`)
	ErrImage = errors.New("面板固件校验失败，请核对正式应用镜像、内嵌版本、发布公钥及 SHA-256")
)

// CheckFile reads from the caller's own firmware mount. Never fetch a URL or
// accept arbitrary bytes to sign. The project, profile, slot size, image checksum
// and key checks mirror the panel release preflight.
func (r Request) CheckFile(dir string, key ed25519.PublicKey) error {
	if !r.Signable() {
		return ErrImage
	}
	return r.checkImage(dir, key)
}

// CheckUnifiedImage validates the uploaded application before a draft exists.
// The security counter is allocated only at publication.
func CheckUnifiedImage(dir, filename, version string, size int64, sha string) error {
	if !UnifiedPanel("esp", version) || size < 384 || size > MaxPanelBytes {
		return ErrImage
	}
	req := Request{Filename: filename, Manifest: Manifest{Target: "esp", Version: version, Size: size, SHA256: sha}}
	return req.checkImage(dir, PublicKey())
}

func (r Request) checkImage(dir string, key ed25519.PublicKey) error {
	if !fileName.MatchString(r.Filename) || len(key) != ed25519.PublicKeySize {
		return ErrImage
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return ErrImage
	}
	defer root.Close()
	info, err := root.Lstat(r.Filename)
	if err != nil || !info.Mode().IsRegular() || info.Size() != r.Size {
		return ErrImage
	}
	f, err := root.Open(r.Filename)
	if err != nil {
		return ErrImage
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, r.Size+1))
	if err != nil || int64(len(b)) != r.Size {
		return ErrImage
	}
	sum := sha256.Sum256(b)
	if hex.EncodeToString(sum[:]) != r.SHA256 {
		return ErrImage
	}
	if r.Target == "dsp" {
		if suffix := CVTEImageSuffix(b, r.Size); suffix == "" || !strings.HasSuffix(r.Version, "-"+suffix) {
			return ErrImage
		}
		return nil
	}
	if !validImage(b, r.Version, key) {
		return ErrImage
	}
	return nil
}

func validImage(b []byte, version string, key ed25519.PublicKey) bool {
	if len(b) < 384 || b[0] != 0xe9 || b[1] < 1 || b[1] > 16 || binary.LittleEndian.Uint16(b[12:]) != 5 ||
		b[23] != 1 || binary.LittleEndian.Uint32(b[32:]) != 0xabcd5432 {
		return false
	}
	fixed := func(field []byte, s string) bool {
		return len(s) < len(field) && string(field[:len(s)]) == s && bytes.Equal(field[len(s):], make([]byte, len(field)-len(s)))
	}
	if !fixed(b[48:80], version) || !fixed(b[80:112], "cs_inv_modbus_full") ||
		!fixed(b[288:352], "CSIV\x01\x00\x01\x00CS-MB-PANEL") {
		return false
	}
	end := len(b) - sha256.Size
	sum := sha256.Sum256(b[:end])
	if !bytes.Equal(sum[:], b[end:]) || !bytes.Contains(b[352:end], key) {
		return false
	}
	pos, checksum := 24, byte(0xef)
	for i := 0; i < int(b[1]); i++ {
		if pos+8 > end {
			return false
		}
		length := binary.LittleEndian.Uint32(b[pos+4:])
		pos += 8
		if (i == 0 && length < 320) || length%4 != 0 || uint64(length) > uint64(end-pos) {
			return false
		}
		for _, v := range b[pos : pos+int(length)] {
			checksum ^= v
		}
		pos += int(length)
	}
	return end%16 == 0 && pos < end && end-pos <= 16 && checksum == b[end-1] && bytes.Equal(b[pos:end-1], make([]byte, end-1-pos))
}
