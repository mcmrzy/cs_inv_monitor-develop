package repository

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
)

var ErrFactoryModelConflict = errors.New("factory model conflicts with registry")

type FactoryModel struct {
	Code     string `json:"code"`
	Kind     string `json:"kind"`
	Name     string `json:"name"`
	Revision int64  `json:"revision"`
}

func (r *ModelRepository) SyncFactoryModel(ctx context.Context, input FactoryModel) (int64, error) {
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	var id int64
	err = tx.QueryRow(ctx, `INSERT INTO device_models
		(model_code, category, model_name, manufacturer, is_active, lifecycle_status, factory_catalog_revision)
		VALUES ($1, $2, $3, '', false, 'draft', $4)
		ON CONFLICT (model_code) DO UPDATE SET
			model_name=EXCLUDED.model_name, updated_at=now(),
			factory_catalog_revision=EXCLUDED.factory_catalog_revision, lock_version=device_models.lock_version+1
		WHERE device_models.category=EXCLUDED.category AND device_models.lifecycle_status<>'retired'
			AND device_models.factory_catalog_revision<EXCLUDED.factory_catalog_revision
		RETURNING id`, input.Code, input.Kind, input.Name, input.Revision).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		// A retry is acknowledged only if the same revision was already applied.
		err = tx.QueryRow(ctx, `SELECT id FROM device_models WHERE model_code=$1 AND category=$2
			AND lifecycle_status<>'retired' AND model_name=$3
			AND factory_catalog_revision=$4`, input.Code, input.Kind, input.Name, input.Revision).Scan(&id)
		if errors.Is(err, pgx.ErrNoRows) {
			return 0, ErrFactoryModelConflict
		}
	}
	if err != nil {
		return 0, err
	}
	return id, tx.Commit(ctx)
}
