package repository

import "context"

func (r *DeviceRepository) RecordEndpointMigration(ctx context.Context, sn string, revision int32, status string) error {
	_, err := r.db.Exec(ctx, `UPDATE endpoint_migration_targets
		SET status=$3, updated_at=now() WHERE sn=$1 AND revision=$2 AND status<>$3
		AND (status IN ('pending','received') OR ($3='rolled_back' AND status='applied'))`, sn, revision, status)
	return err
}
