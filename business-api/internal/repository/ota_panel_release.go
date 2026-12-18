package repository

import (
	"context"
	"errors"
	"math"

	"github.com/jackc/pgx/v5"

	"inv-api-server/internal/model"
	"inv-api-server/internal/otarelease"
)

type PanelSigner func(context.Context, *model.Firmware) (string, error)

func panelManifest(f *model.Firmware) otarelease.Manifest {
	return otarelease.Manifest{Target: f.TargetChip, Version: f.Version, Size: f.FileSize, SHA256: f.FileSHA256, SecurityVersion: f.SecurityVersion}
}

func validReleaseProfile(f *model.Firmware) bool {
	if f.Model == otarelease.UnifiedScope {
		return otarelease.UnifiedPanel(f.TargetChip, f.Version) && len(f.BoardCodes) == 0 && len(f.HardwareVersions) == 0
	}
	if (f.TargetChip == "dsp" && otarelease.CVTESuffix(f.Model) != "") || otarelease.Required("dsp", f.Version) {
		return otarelease.CVTEMatches(f.Model, f.TargetChip, f.Version)
	}
	return true
}

func validPanelRelease(f *model.Firmware) bool {
	if !validReleaseProfile(f) {
		return false
	}
	if !otarelease.Required(f.TargetChip, f.Version) {
		return true
	}
	m := panelManifest(f)
	return m.Signable() && m.Verify(otarelease.PublicKey(), f.ReleaseSignature)
}

// The caller holds the firmware row lock. Serialize each target’s anti-rollback
// counter across models. A previously issued manifest may be shared verbatim
// because V1 signs target/version/size/hash/security_version, not model or URL.
func preparePanelRelease(ctx context.Context, tx pgx.Tx, f model.Firmware, sign PanelSigner) error {
	if !validReleaseProfile(&f) {
		return otarelease.ErrInvalid
	}
	id := f.ID
	var err error
	if !otarelease.Required(f.TargetChip, f.Version) {
		return nil
	}
	if _, err = tx.Exec(ctx, "SELECT pg_advisory_xact_lock(174401, 1)"); err != nil {
		return err
	}
	var highest, own uint32
	err = tx.QueryRow(ctx, `SELECT COALESCE(MAX(security_version),0),
 COALESCE(MAX(security_version) FILTER (WHERE model=ANY($1::text[]) AND id<>$2),0)
 FROM firmware_versions WHERE target_chip=$3 AND published_at IS NOT NULL`, otarelease.OverlappingScopes(f.Model, f.TargetChip), id, f.TargetChip).Scan(&highest, &own)
	if err != nil {
		return err
	}
	if f.SecurityVersion == 0 && f.ReleaseSignature == "" {
		err = tx.QueryRow(ctx, `SELECT security_version,release_signature FROM firmware_versions
 WHERE target_chip=$4 AND version=$1 AND file_size=$2 AND file_sha256=$3
 AND published_at IS NOT NULL AND security_version>0
 ORDER BY security_version DESC LIMIT 1`, f.Version, f.FileSize, f.FileSHA256, f.TargetChip).Scan(&f.SecurityVersion, &f.ReleaseSignature)
		if errors.Is(err, pgx.ErrNoRows) {
			if highest == math.MaxUint32 {
				return errors.New("固件安全版本已达到上限，未发布")
			}
			f.SecurityVersion = highest + 1
			err = nil
		}
		if err != nil {
			return err
		}
	} else if !validPanelRelease(&f) {
		return otarelease.ErrInvalid
	}
	if f.SecurityVersion <= own {
		return errors.New("该型号已有更高或相同的安全版本，请发布新固件")
	}
	// Pre-signed uploads cannot reuse a security version bound to different bytes.
	var conflict bool
	err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM firmware_versions WHERE target_chip=$6 AND id<>$1
 AND published_at IS NOT NULL AND security_version=$2 AND
 (version,file_size,file_sha256) IS DISTINCT FROM ($3::varchar,$4::bigint,$5::text))`,
		id, f.SecurityVersion, f.Version, f.FileSize, f.FileSHA256, f.TargetChip).Scan(&conflict)
	if err != nil {
		return err
	}
	if conflict {
		return errors.New("此安全版本已用于其他固件，未发布")
	}
	if sign == nil {
		return otarelease.ErrUnavailable
	}
	f.ReleaseSignature, err = sign(ctx, &f)
	if err != nil {
		return err
	}
	if !validPanelRelease(&f) {
		return otarelease.ErrInvalid
	}
	_, err = tx.Exec(ctx, `UPDATE firmware_versions SET security_version=$2,release_signature=$3 WHERE id=$1`, id, f.SecurityVersion, f.ReleaseSignature)
	return err
}
