// ota-signer is a separate socket-activated process. It shares neither the
// business API's database credentials nor its writable firmware mount.
package main

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ed25519"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"go.uber.org/zap"
	"inv-api-server/internal/otarelease"
	"inv-api-server/pkg/logger"
)

func loadKey(dir string, want ed25519.PublicKey) (ed25519.PrivateKey, error) {
	bad := errors.New("missing or mismatched OTA credential")
	wrapping, err := os.ReadFile(filepath.Join(dir, "ota-host-key"))
	if err != nil || len(wrapping) != 32 {
		return nil, bad
	}
	defer clear(wrapping)
	envelope, err := os.ReadFile(filepath.Join(dir, "ota-ed25519.enc"))
	if err != nil || len(envelope) > 4096 {
		return nil, bad
	}
	blockCipher, err := aes.NewCipher(wrapping)
	if err != nil {
		return nil, bad
	}
	gcm, err := cipher.NewGCM(blockCipher)
	if err != nil || len(envelope) < gcm.NonceSize()+gcm.Overhead() {
		return nil, bad
	}
	n := gcm.NonceSize()
	data, err := gcm.Open(nil, envelope[:n], envelope[n:], want)
	if err != nil {
		return nil, bad
	}
	defer clear(data)
	block, rest := pem.Decode(data)
	if block == nil || block.Type != "PRIVATE KEY" || len(bytes.TrimSpace(rest)) != 0 {
		return nil, bad
	}
	defer clear(block.Bytes)
	raw, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	key, ok := raw.(ed25519.PrivateKey)
	if err != nil || !ok || !key.Public().(ed25519.PublicKey).Equal(want) {
		return nil, bad
	}
	return key, nil
}

func handler(dir string, key ed25519.PrivateKey) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST "+otarelease.SignPath, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Content-Type") != "application/json" {
			w.WriteHeader(http.StatusUnsupportedMediaType)
			return
		}
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 2048))
		dec.DisallowUnknownFields()
		var req otarelease.Request
		if dec.Decode(&req) != nil || dec.Decode(new(any)) != io.EOF {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if req.CheckFile(dir, key.Public().(ed25519.PublicKey)) != nil {
			w.WriteHeader(http.StatusUnprocessableEntity)
			return
		}
		signature := ed25519.Sign(key, req.Message())
		logger.Info("Signed OTA release", zap.String("target", req.Target), zap.String("version", req.Version), zap.String("sha256", req.SHA256), zap.Uint32("security_version", req.SecurityVersion))
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		_ = json.NewEncoder(w).Encode(otarelease.Response{Signature: base64.StdEncoding.EncodeToString(signature)})
	})
	return mux
}
func run() error {
	cred := os.Getenv("CREDENTIALS_DIRECTORY")
	dir := os.Getenv("FIRMWARE_DATA_DIR")
	if !filepath.IsAbs(cred) || !filepath.IsAbs(dir) || os.Getenv("LISTEN_PID") != strconv.Itoa(os.Getpid()) || os.Getenv("LISTEN_FDS") != "1" {
		return errors.New("requires systemd credentials, a firmware directory and one Unix socket")
	}
	fd := os.NewFile(3, "ota-signer.socket")
	if fd == nil {
		return errors.New("missing socket")
	}
	ln, err := net.FileListener(fd)
	_ = fd.Close()
	if err != nil {
		return err
	}
	defer ln.Close()
	if ln.Addr().Network() != "unix" {
		return errors.New("only a Unix socket is permitted")
	}
	key, err := loadKey(cred, otarelease.PublicKey())
	if err != nil {
		return err
	}
	defer clear(key)
	server := &http.Server{Handler: handler(dir, key), ReadTimeout: 3 * time.Second, WriteTimeout: 4 * time.Second, IdleTimeout: 5 * time.Second, MaxHeaderBytes: 4096}
	return server.Serve(ln)
}
func main() {
	if logger.Init(zap.NewProductionConfig()) != nil {
		os.Exit(1)
	}
	if err := run(); err != nil {
		logger.Fatal("OTA signer stopped", zap.Error(err))
		os.Exit(1)
	}
}
