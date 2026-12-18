package main

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"inv-api-server/internal/otarelease"
)

func fixture(t *testing.T, dir string, pub ed25519.PublicKey) otarelease.Request {
	t.Helper()
	b := make([]byte, 432)
	b[0], b[1], b[12], b[23] = 0xe9, 1, 5, 1
	binary.LittleEndian.PutUint32(b[28:], 352)
	binary.LittleEndian.PutUint32(b[32:], 0xabcd5432)
	version := "0.6.23-modbus-unified"
	copy(b[48:], version)
	copy(b[80:], "cs_inv_modbus_full")
	copy(b[288:], "CSIV\x01\x00\x01\x00CS-MB-PANEL")
	copy(b[352:], pub)
	b[399] = 0xef
	for _, v := range b[32:384] {
		b[399] ^= v
	}
	tail := sha256.Sum256(b[:400])
	copy(b[400:], tail[:])
	sum := sha256.Sum256(b)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "image.bin"), b, 0600))
	return otarelease.Request{Filename: "image.bin", Manifest: otarelease.Manifest{Target: "esp", Version: version, Size: int64(len(b)), SHA256: hex.EncodeToString(sum[:]), SecurityVersion: 2}}
}

func TestCVTESigner(t *testing.T) {
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	dir := t.TempDir()
	image := make([]byte, 254464)
	h, err := hex.DecodeString("18be67840001f800030040c00300010049564d48364b5542e003")
	require.NoError(t, err)
	copy(image, h)
	if path := os.Getenv("CVTE_TEST_BIN"); path != "" {
		image, err = os.ReadFile(path)
		require.NoError(t, err)
	}
	sum := sha256.Sum256(image)
	req := otarelease.Request{Filename: "6KU.bin", Manifest: otarelease.Manifest{Target: "dsp", Version: "1.1.9-1.1.18-cvte6p", Size: int64(len(image)), SHA256: hex.EncodeToString(sum[:]), SecurityVersion: 1}}
	require.NoError(t, os.WriteFile(filepath.Join(dir, req.Filename), image, 0600))
	sign := func() *httptest.ResponseRecorder {
		data, err := json.Marshal(req)
		require.NoError(t, err)
		r := httptest.NewRequest("POST", otarelease.SignPath, bytes.NewReader(data))
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		handler(dir, key).ServeHTTP(w, r)
		return w
	}
	w := sign()
	require.Equal(t, http.StatusOK, w.Code)
	var result otarelease.Response
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &result))
	require.True(t, req.Verify(pub, result.Signature))
	req.Version = "1.1.9"
	require.Equal(t, http.StatusUnprocessableEntity, sign().Code)
	if fixtures := os.Getenv("CVTE_FIXTURES"); fixtures != "" {
		for file, version := range map[string]string{"2.bin": "1.0.8-cvte2", "3.bin": "1.2.3-cvte3", "12.bin": "5.1.29-cvte12"} {
			data, err := os.ReadFile(filepath.Join(fixtures, file))
			require.NoError(t, err)
			req.Filename = file
			req.Version = version
			req.Size = int64(len(data))
			hash := sha256.Sum256(data)
			req.SHA256 = hex.EncodeToString(hash[:])
			require.NoError(t, os.WriteFile(filepath.Join(dir, file), data, 0600))
			w := sign()
			require.Equal(t, http.StatusOK, w.Code)
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &result))
			require.True(t, req.Verify(pub, result.Signature))
			req.Version = "1.1.9-1.1.18-cvte6p"
			require.False(t, req.Verify(pub, result.Signature))
			require.Equal(t, http.StatusUnprocessableEntity, sign().Code)
		}
	}
}

func TestSignerChecksFileAndKey(t *testing.T) {
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	dir := t.TempDir()
	req := fixture(t, dir, pub)
	der, err := x509.MarshalPKCS8PrivateKey(key)
	require.NoError(t, err)
	wrapping := make([]byte, 32)
	_, err = rand.Read(wrapping)
	require.NoError(t, err)
	block, err := aes.NewCipher(wrapping)
	require.NoError(t, err)
	gcm, err := cipher.NewGCMWithRandomNonce(block)
	require.NoError(t, err)
	envelope := gcm.Seal(nil, nil, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}), pub)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "ota-host-key"), wrapping, 0600))
	path := filepath.Join(dir, "ota-ed25519.enc")
	require.NoError(t, os.WriteFile(path, envelope, 0600))
	loaded, err := loadKey(dir, pub)
	require.NoError(t, err)
	_, err = loadKey(dir, otarelease.PublicKey())
	require.Error(t, err)
	envelope[len(envelope)-1] ^= 1
	require.NoError(t, os.WriteFile(path, envelope, 0600))
	_, err = loadKey(dir, pub)
	require.Error(t, err)
	h := handler(dir, loaded)
	send := func(in otarelease.Request) *httptest.ResponseRecorder {
		data, e := json.Marshal(in)
		require.NoError(t, e)
		r := httptest.NewRequest("POST", otarelease.SignPath, bytes.NewReader(data))
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	w := send(req)
	require.Equal(t, http.StatusOK, w.Code)
	var result otarelease.Response
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &result))
	require.True(t, req.Verify(pub, result.Signature))
	require.False(t, req.Verify(otarelease.PublicKey(), result.Signature))
	for _, edit := range []func(*otarelease.Request){
		func(m *otarelease.Request) { m.Filename = "../image.bin" },
		func(m *otarelease.Request) { m.Filename = "https://example.com/image.bin" },
		func(m *otarelease.Request) { m.SecurityVersion = 0 },
		func(m *otarelease.Request) { m.Target = "arm" },
		func(m *otarelease.Request) { m.Version = "0.6.24-modbus-full" },
		func(m *otarelease.Request) { m.Size++ },
		func(m *otarelease.Request) { m.SHA256 = strings.Repeat("0", 64) },
	} {
		bad := req
		edit(&bad)
		require.Equal(t, 422, send(bad).Code)
	}
	// Changing a byte and declaring its new whole-file hash still fails the image trailer.
	file := filepath.Join(dir, req.Filename)
	data, err := os.ReadFile(file)
	require.NoError(t, err)
	data[120]++
	require.NoError(t, os.WriteFile(file, data, 0600))
	sum := sha256.Sum256(data)
	req.SHA256 = hex.EncodeToString(sum[:])
	require.Equal(t, 422, send(req).Code)
}

func TestUnixSigningRoundTrip(t *testing.T) {
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	dir := t.TempDir()
	req := fixture(t, dir, pub)
	socket := filepath.Join(os.TempDir(), "ota-"+hex.EncodeToString(pub[:8])+".sock")
	ln, err := net.Listen("unix", socket)
	require.NoError(t, err)
	srv := http.Server{Handler: handler(dir, key)}
	go func() { _ = srv.Serve(ln) }()
	defer srv.Close()
	signature, err := otarelease.Sign(context.Background(), socket, req)
	require.NoError(t, err)
	require.True(t, req.Verify(pub, signature))
	req.SecurityVersion++
	require.False(t, req.Verify(pub, signature))
	req.Filename = "missing.bin"
	_, err = otarelease.Sign(context.Background(), socket, req)
	require.ErrorIs(t, err, otarelease.ErrImage)
	_, err = otarelease.Sign(context.Background(), "", req)
	require.ErrorIs(t, err, otarelease.ErrUnavailable)
}
