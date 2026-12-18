//go:build integration

package handler

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"inv-api-server/internal/otarelease"
	"inv-api-server/internal/repository"
	"inv-api-server/internal/service"
)

// Optional end-to-end upload with a local application BIN. One connection keeps
// all writes confined to a temporary table that disappears when the test ends.
func TestUnifiedPanelApplicationUpload(t *testing.T) {
	path, dsn := os.Getenv("TEST_UNIFIED_PANEL_IMAGE"), os.Getenv("TEST_OTA_HARDWARE_DSN")
	if path == "" || dsn == "" {
		t.Skip("requires a local unified panel BIN and PostgreSQL test server")
	}
	ctx := context.Background()
	db := temporaryFirmwareDB(t, dsn)
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	req := multipartRequest(t, "/ota/firmware", map[string]string{"model": otarelease.UnifiedScope, "target_chip": "esp"}, "panel.bin", data)
	c, w := newUploadTestContext(t, req)
	svc := service.NewOTAService(repository.NewOTARepository(db), nil, "", "", "", "", "", "", db, nil)
	h := &OTAHandler{otaService: svc}
	h.CreateFirmware(c)
	code, message := decodeCodeAndMessage(t, w)
	require.Zero(t, code, message)
	var n int
	require.NoError(t, db.QueryRow(ctx, `SELECT count(*) FROM pg_temp.firmware_versions WHERE model=$1 AND target_chip='esp' AND status=0 AND release_status='draft' AND file_size=$2`, otarelease.UnifiedScope, len(data)).Scan(&n))
	require.Equal(t, 1, n)
	files, err := os.ReadDir(os.Getenv("FIRMWARE_DATA_DIR"))
	require.NoError(t, err)
	require.Len(t, files, 2) // staging directory and the single application
}

func temporaryFirmwareDB(t *testing.T, dsn string) *pgxpool.Pool {
	t.Helper()
	ctx := context.Background()
	cfg, err := pgxpool.ParseConfig(dsn)
	require.NoError(t, err)
	require.Contains(t, []string{"127.0.0.1", "localhost", "::1"}, cfg.ConnConfig.Host)
	cfg.MaxConns = 1
	db, err := pgxpool.NewWithConfig(ctx, cfg)
	require.NoError(t, err)
	t.Cleanup(db.Close)
	_, err = db.Exec(ctx, `CREATE TEMP TABLE firmware_versions (
    id bigserial PRIMARY KEY, model text,target_chip text,version text,file_url text,file_size bigint,
    file_md5 text,file_sha256 text,security_version bigint,release_signature text,changelog text,
    is_force boolean,uploaded_by bigint,status int,release_status text,created_at timestamptz)`)
	require.NoError(t, err)
	return db
}

func TestCVTEVendorUploads(t *testing.T) {
	dir, dsn := os.Getenv("CVTE_FIXTURES"), os.Getenv("TEST_OTA_HARDWARE_DSN")
	if dir == "" || dsn == "" {
		t.Skip("requires vendor BIN fixtures and local PostgreSQL")
	}
	db := temporaryFirmwareDB(t, dsn)
	h := &OTAHandler{otaService: service.NewOTAService(repository.NewOTARepository(db), nil, "", "", "", "", "", "", db, nil)}
	for _, tc := range []struct{ file, name, model, version string }{
		{"2.bin", "PWR_2KH_12H1_A_Release_APP_V1.0.8_EN(1).bin", "PWR2KH12H1", "1.0.8-cvte2"},
		{"3.bin", "INV3-5K_EN(1).bin", "3KU", "1.2.3-cvte3"},
		{"6.bin", "InvertProject_EN.bin", "6KU", "1.1.9-1.1.18-cvte6p"},
		{"12.bin", "InvertProject_EN.bin", "12KU", "5.1.29-cvte12"},
	} {
		t.Run(tc.model, func(t *testing.T) {
			data, err := os.ReadFile(filepath.Join(dir, tc.file))
			require.NoError(t, err)
			upload := func(model, chip, version string, want int) {
				req := multipartRequest(t, "/ota/firmware", map[string]string{"model": model, "target_chip": chip, "version": version}, tc.name, data)
				c, w := newUploadTestContext(t, req)
				h.CreateFirmware(c)
				code, msg := decodeCodeAndMessage(t, w)
				require.Equal(t, want, code, msg)
				require.Empty(t, stagingEntries(t, os.Getenv("FIRMWARE_DATA_DIR")))
			}
			upload(tc.model, "esp", tc.version, 400)
			upload(tc.model, "dsp", "", 400)
			upload(tc.model, "dsp", "1.2.3", 400)
			if tc.model != "6KU" {
				upload("6KU", "dsp", "1.1.9-1.1.18-cvte6p", 400)
			}
			upload(tc.model, "dsp", tc.version, 0)
			var n int
			require.NoError(t, db.QueryRow(context.Background(), `SELECT count(*) FROM pg_temp.firmware_versions WHERE model=$1 AND target_chip='dsp' AND version=$2 AND status=0 AND release_status='draft' AND file_size=$3 AND file_sha256=$4`, tc.model, tc.version, len(data), fmt.Sprintf("%x", sha256.Sum256(data))).Scan(&n))
			require.Equal(t, 1, n)
		})
	}
}
