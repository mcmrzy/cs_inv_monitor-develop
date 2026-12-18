package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"inv-api-server/internal/model"
	"inv-api-server/internal/otarelease"
)

func panelFixture() model.Firmware {
	return model.Firmware{TargetChip: "esp", Version: "0.6.22-modbus-unified", FileSize: 1560208, FileSHA256: "f175f4acac67dcad234f560fe1b5f1959082aa0afd25502cfa512c37c81ddead", SecurityVersion: 1, ReleaseSignature: "02Gx/fmRWu/ICG3Q40jsYoe5Cjvg7div3FtOqDPRuux+oRpm/3ONd2M7/YtqOoOhANddiP2+YFG1lL2olbJjAQ=="}
}

func TestPanelSignatureState(t *testing.T) {
	f := panelFixture()
	require.Equal(t, "verified", panelSignatureState(&f))
	f.SecurityVersion++
	require.Equal(t, "invalid", panelSignatureState(&f))
	f.ReleaseSignature = ""
	f.SecurityVersion = 0
	f.ReleaseStatus = "draft"
	require.Equal(t, "pending", panelSignatureState(&f))
	f.ReleaseStatus = "published"
	require.Equal(t, "missing", panelSignatureState(&f))
	f.TargetChip = "arm"
	require.Empty(t, panelSignatureState(&f))
}

// Optional compatibility check against an archived public application image.
// The test uses an already published signature and never needs signing credentials.
func TestPanelArchivedImage(t *testing.T) {
	path := os.Getenv("TEST_PANEL_0622_IMAGE")
	if path == "" {
		t.Skip("set TEST_PANEL_0622_IMAGE to the archived unified application")
	}
	t.Setenv("FIRMWARE_DATA_DIR", filepath.Dir(path))
	f := panelFixture()
	f.FileURL = "/firmware/" + filepath.Base(path)
	svc := &OTAService{}
	sig, err := svc.signPanel(context.Background(), &f)
	require.NoError(t, err)
	require.Equal(t, f.ReleaseSignature, sig)
	f.ReleaseSignature = ""
	t.Setenv("OTA_SIGNER_SOCKET", "")
	_, err = svc.signPanel(context.Background(), &f)
	require.ErrorIs(t, err, otarelease.ErrUnavailable)
	seed := sha256.Sum256([]byte(t.Name() + time.Now().String()))
	socket := filepath.Join(os.TempDir(), "ota-"+hex.EncodeToString(seed[:8])+".sock")
	ln, err := net.Listen("unix", socket)
	require.NoError(t, err)
	t.Setenv("OTA_SIGNER_SOCKET", socket)
	server := http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req otarelease.Request
		if r.URL.Path != otarelease.SignPath || json.NewDecoder(r.Body).Decode(&req) != nil || req.Filename != filepath.Base(path) || !req.Verify(otarelease.PublicKey(), sig) {
			w.WriteHeader(422)
			return
		}
		_ = json.NewEncoder(w).Encode(otarelease.Response{Signature: sig})
	})}
	go func() { _ = server.Serve(ln) }()
	defer server.Close()
	f.ReleaseSignature, err = svc.signPanel(context.Background(), &f)
	require.NoError(t, err)
	require.Equal(t, "verified", panelSignatureState(&f))
	f.FileURL = "https://example.com/foreign.bin"
	_, err = svc.signPanel(context.Background(), &f)
	require.ErrorIs(t, err, otarelease.ErrImage)
}
