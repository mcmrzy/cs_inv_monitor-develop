//go:build integration

package repository

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"inv-api-server/internal/model"
	"inv-api-server/internal/otarelease"
)

func TestUnifiedPanelRelease(t *testing.T) {
	ctx := context.Background()
	pool := setupOTAHardwareDB(t, true)
	repo := NewOTARepository(pool)
	hardwareExec(t, pool, `INSERT INTO users(id,status,is_system_admin) VALUES(7,1,TRUE);
    INSERT INTO organizations(id,root_tenant_id,status) VALUES(11,7,'active');
    INSERT INTO organization_memberships(id,root_tenant_id,organization_id,user_id,version,status) VALUES(21,7,11,7,1,'active');
    INSERT INTO devices(sn,model) VALUES('two','PWR2KH12H1'),('three','3KU'),('six','6KU'),('twelve','12KU'),('other','L10'),('unknown','CS-MB-PANEL')`)
	f := &model.Firmware{Model: otarelease.UnifiedScope, TargetChip: "esp", Version: "0.6.22-modbus-unified", FileURL: "/firmware/test.bin", FileSize: 1560208, FileSHA256: "f175f4acac67dcad234f560fe1b5f1959082aa0afd25502cfa512c37c81ddead"}
	require.NoError(t, repo.CreateFirmware(ctx, f))
	rows, err := repo.ListFirmware(ctx, "")
	require.NoError(t, err)
	require.Len(t, rows, 1)
	hidden, err := repo.ListPublishedFirmwareForDevice(ctx, "six", "esp")
	require.NoError(t, err)
	require.Empty(t, hidden)
	opts := model.FirmwarePublishOptions{RolloutPercent: 100, RolloutType: "device", RolloutTargets: "six"}
	require.NoError(t, repo.PublishWithSigner(ctx, f.ID, 7, opts, func(context.Context, *model.Firmware) (string, error) { return panel022Signature, nil }))
	fw, err := repo.GetFirmware(ctx, f.ID)
	require.NoError(t, err)
	actor := model.ActorContext{UserID: 7, RootTenantID: 7, OrganizationID: 11, MembershipID: 21, MembershipVersion: 1}
	plan := model.ScopePlan{Actor: actor, PermissionCode: "devices:view", ResourceType: "device"}
	candidates, err := repo.ListTaskCandidates(ctx, fw, plan, true)
	require.NoError(t, err)
	require.Equal(t, 4, candidates.Total)
	require.Equal(t, 1, candidates.EligibleCount)
	_, _, err = repo.ValidateFirmwareForDevice(ctx, "two", f.ID)
	require.ErrorIs(t, err, ErrFirmwareOutsideRollout)
	require.NoError(t, repo.UpdateFirmwareRollout(ctx, f.ID, model.FirmwarePublishOptions{RolloutPercent: 100, RolloutType: "all"}))
	for sn, code := range map[string]string{"two": "PWR2KH12H1", "three": "3KU", "six": "6KU", "twelve": "12KU"} {
		admin, err := repo.ListFirmware(ctx, code)
		require.NoError(t, err)
		require.Len(t, admin, 1)
		require.Equal(t, otarelease.UnifiedScope, admin[0].Model)
		latest, err := repo.GetLatestFirmware(ctx, sn, code, "esp")
		require.NoError(t, err)
		require.Equal(t, code, latest.Model)
		require.Equal(t, f.ID, latest.ID)
		byVersion, err := repo.FindFirmwareByVersion(ctx, code, f.Version, "esp")
		require.NoError(t, err)
		require.Equal(t, f.ID, byVersion.ID)
		_, _, err = repo.ValidateFirmwareForDevice(ctx, sn, f.ID)
		require.NoError(t, err)
	}
	for _, sn := range []string{"other", "unknown"} {
		list, err := repo.ListPublishedFirmwareForDevice(ctx, sn, "esp")
		require.NoError(t, err)
		require.Empty(t, list)
		_, _, err = repo.ValidateFirmwareForDevice(ctx, sn, f.ID)
		require.Equal(t, "firmware_incompatible", OTAEligibilityReason(err))
	}
	// A direct database insert must not bypass the device or chip boundary.
	for _, invalid := range []struct{ sn, chip string }{{"other", "esp"}, {"unknown", "esp"}, {"six", "dsp"}} {
		_, err = pool.Exec(ctx, `INSERT INTO device_upgrades(device_sn,firmware_id,target_chip,firmware_version) VALUES($1,$2,$3,$4)`, invalid.sn, f.ID, invalid.chip, f.Version)
		require.ErrorContains(t, err, "firmware_incompatible")
	}
	_, err = repo.CreateTaskFromLocalOTA(ctx, 7, "three", "esp", f.Version, "")
	require.NoError(t, err)
	devices, err := repo.GetDevicesByFirmwareVersion(ctx, f.Model, "esp", f.Version)
	require.NoError(t, err)
	require.Len(t, devices, 1)
	require.Equal(t, "three", devices[0].SN)
	refs, err := repo.CreateIndependentFirmwareTasks(ctx, 7, "twelve", []int64{f.ID}, "test", "trigger", "")
	require.NoError(t, err)
	require.Len(t, refs, 1)
	require.NoError(t, repo.DisableFirmware(ctx, f.ID, 7))
	_, _, err = repo.ValidateFirmwareForDevice(ctx, "six", f.ID)
	require.ErrorIs(t, err, ErrFirmwareNotPublished)
}
