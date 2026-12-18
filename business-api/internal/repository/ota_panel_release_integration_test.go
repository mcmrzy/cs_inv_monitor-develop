//go:build integration

package repository

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"
	"inv-api-server/internal/model"
	"inv-api-server/internal/otarelease"
)

// Public signature of the same 0.6.22 application issued for both models.
// This is a verification vector, never a test signing key.
const panel022Signature = "02Gx/fmRWu/ICG3Q40jsYoe5Cjvg7div3FtOqDPRuux+oRpm/3ONd2M7/YtqOoOhANddiP2+YFG1lL2olbJjAQ=="

func TestPanelPublishingAtomic(t *testing.T) {
	ctx := context.Background()
	pool := setupOTAHardwareDB(t, false)
	hardwareExec(t, pool, `CREATE TABLE firmware_hardware_versions(firmware_id bigint,hardware_version text);
 CREATE TABLE firmware_board_types(firmware_id bigint,board_code text);`)
	repo := NewOTARepository(pool)
	insert := func(name, version string) int64 {
		f := &model.Firmware{Model: name, TargetChip: "esp", Version: version, FileURL: "/firmware/example.bin", FileSize: 1560208, FileSHA256: "f175f4acac67dcad234f560fe1b5f1959082aa0afd25502cfa512c37c81ddead"}
		require.NoError(t, repo.CreateFirmware(ctx, f))
		return f.ID
	}
	opts := model.FirmwarePublishOptions{RolloutPercent: 100, RolloutType: "all"}
	first := insert("6KU", "0.6.22-modbus-unified")
	second := insert("PWR2KH12H1", "0.6.22-modbus-unified")
	verifyDraft := func(id int64) {
		f, err := repo.GetFirmware(ctx, id)
		require.NoError(t, err)
		require.Equal(t, "draft", f.ReleaseStatus)
		require.Zero(t, f.SecurityVersion)
		require.Empty(t, f.ReleaseSignature)
		require.Nil(t, f.PublishedAt)
	}
	require.ErrorIs(t, repo.PublishFirmware(ctx, first, 1, opts), otarelease.ErrUnavailable)
	verifyDraft(first)
	require.ErrorIs(t, repo.PublishWithSigner(ctx, first, 1, opts, func(context.Context, *model.Firmware) (string, error) { return "bad", nil }), otarelease.ErrInvalid)
	verifyDraft(first)
	var calls atomic.Int32
	sign := func(ctx context.Context, f *model.Firmware) (string, error) {
		if f.SecurityVersion != 1 {
			return "", fmt.Errorf("unexpected security version %d", f.SecurityVersion)
		}
		if f.ReleaseSignature != "" {
			return f.ReleaseSignature, nil
		}
		calls.Add(1)
		return panel022Signature, nil
	}
	results := make(chan error, 2)
	for _, id := range []int64{first, second} {
		go func() { results <- repo.PublishWithSigner(ctx, id, 1, opts, sign) }()
	}
	for range 2 {
		require.NoError(t, <-results)
	}
	require.EqualValues(t, 1, calls.Load())
	for _, id := range []int64{first, second} {
		f, err := repo.GetFirmware(ctx, id)
		require.NoError(t, err)
		require.Equal(t, "published", f.ReleaseStatus)
		require.EqualValues(t, 1, f.SecurityVersion)
		require.True(t, validPanelRelease(f))
		require.NoError(t, evaluateFirmwareForDevice(otaDeviceMetadata{Model: f.Model}, f, "test"))
		f.ReleaseSignature = ""
		require.Equal(t, "firmware_signature_required", OTAEligibilityReason(evaluateFirmwareForDevice(otaDeviceMetadata{Model: f.Model}, f, "test")))
	}
	require.NoError(t, repo.PublishWithSigner(ctx, second, 1, opts, sign))
	require.EqualValues(t, 1, calls.Load())
	require.NoError(t, repo.DisableFirmware(ctx, first, 1))
	require.NoError(t, repo.DisableFirmware(ctx, second, 1))
	next := insert("6KU", "0.6.23-modbus-unified")
	stopped := errors.New("stop before signing")
	err := repo.PublishWithSigner(ctx, next, 1, opts, func(ctx context.Context, f *model.Firmware) (string, error) {
		require.EqualValues(t, 2, f.SecurityVersion)
		return "", stopped
	})
	require.ErrorIs(t, err, stopped)
	verifyDraft(next)
	// A valid signature for a previous image must not publish a different version.
	require.ErrorIs(t, repo.PublishWithSigner(ctx, next, 1, opts, func(context.Context, *model.Firmware) (string, error) { return panel022Signature, nil }), otarelease.ErrInvalid)
	verifyDraft(next)
	legacy := insert("L10", "1.2.3")
	require.NoError(t, repo.PublishFirmware(ctx, legacy, 1, opts))
}
