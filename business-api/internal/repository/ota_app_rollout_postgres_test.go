//go:build integration

package repository

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"
	"inv-api-server/internal/model"
)

func TestAppRolloutFallback(t *testing.T) {
	pool := setupOTAHardwareDB(t, false)
	ctx := context.Background()
	hardwareExec(t, pool, `CREATE TABLE app_versions (id bigserial PRIMARY KEY,platform text,version_code int,version_name text,download_url text,file_size bigint,file_md5 text,
 changelog text,is_force bool,min_supported_version int,rollout_percentage int,status int,created_by bigint,
 file_sha256 text,package_name text,file_name text,min_sdk int,target_sdk int,is_rolled_back bool default false,rolled_back_at timestamptz,created_at timestamptz default now(),updated_at timestamptz)`)
	repo := NewOTARepository(pool)
	_, err := repo.GetLatestAppVersion(ctx, "android")
	require.True(t, errors.Is(err, pgx.ErrNoRows))
	stable := model.AppVersion{Platform: "android", VersionCode: 1, RolloutPercentage: 100}
	next := model.AppVersion{Platform: "android", VersionCode: 2, RolloutPercentage: 0}
	require.NoError(t, repo.CreateAppVersion(ctx, &stable))
	require.NoError(t, repo.CreateAppVersion(ctx, &next))
	check := func(threshold, want int) {
		got, err := repo.GetAppVersionForRollout(ctx, "android", threshold)
		require.NoError(t, err)
		require.Equal(t, want, got.VersionCode)
	}
	check(1, 1)
	require.NoError(t, repo.UpdateAppVersionRollout(ctx, next.ID, 10))
	check(10, 2)
	check(11, 1)
	public, err := repo.GetLatestAppVersion(ctx, "android")
	require.NoError(t, err)
	require.Equal(t, stable.ID, public.ID)
	require.NoError(t, repo.UpdateAppVersionRollout(ctx, next.ID, 100))
	check(100, 2)
	require.NoError(t, repo.RollbackAppVersion(ctx, next.ID))
	check(1, 1)
	require.NoError(t, repo.RestoreAppVersion(ctx, next.ID, 0))
	check(1, 1)
	require.NoError(t, repo.UpdateAppVersionRollout(ctx, stable.ID, 0))
	_, err = repo.GetLatestAppVersion(ctx, "android")
	require.ErrorIs(t, err, pgx.ErrNoRows)
}
