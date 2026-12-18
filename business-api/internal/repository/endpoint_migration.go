package repository

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"inv-api-server/internal/model"
)

var ErrEndpointMigrationTargets = errors.New("endpoint migration targets must be registered devices")

type EndpointMigrationRepository struct{ db *pgxpool.Pool }

func NewEndpointMigrationRepository(db *pgxpool.Pool) *EndpointMigrationRepository {
	return &EndpointMigrationRepository{db: db}
}

const endpointMigrationColumns = `m.revision,m.scope,m.api_base_url,m.mqtt_host,m.mqtt_port,m.app_percent,
	m.created_by,m.created_at,m.paused_at`

func scanEndpointMigration(row pgx.Row) (model.EndpointMigration, error) {
	var m model.EndpointMigration
	err := row.Scan(&m.Revision, &m.Scope, &m.APIBaseURL, &m.MQTTHost, &m.MQTTPort, &m.AppPercent,
		&m.CreatedBy, &m.CreatedAt, &m.PausedAt)
	return m, err
}

func (r *EndpointMigrationRepository) Create(ctx context.Context, input model.EndpointMigrationInput, actor int64) (model.EndpointMigration, error) {
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return model.EndpointMigration{}, fmt.Errorf("begin endpoint migration: %w", err)
	}
	defer tx.Rollback(ctx)
	// Serialize revision allocation and commit across API instances.
	if _, err := tx.Exec(ctx, `LOCK TABLE endpoint_migrations IN SHARE ROW EXCLUSIVE MODE`); err != nil {
		return model.EndpointMigration{}, fmt.Errorf("lock endpoint migration revisions: %w", err)
	}
	m, err := scanEndpointMigration(tx.QueryRow(ctx, `INSERT INTO endpoint_migrations AS m
		(scope, api_base_url, mqtt_host, mqtt_port, app_percent, created_by) VALUES ($1,$2,$3,$4,$5,$6)
		RETURNING `+endpointMigrationColumns, input.Scope, input.APIBaseURL, input.MQTTHost, input.MQTTPort, input.AppPercent, actor))
	if err != nil {
		return m, fmt.Errorf("insert endpoint migration: %w", err)
	}
	if len(input.Targets) != 0 {
		tag, err := tx.Exec(ctx, `INSERT INTO endpoint_migration_targets (revision, sn)
			SELECT $1, d.sn FROM devices d WHERE d.sn = ANY($2) AND d.deleted_at IS NULL`,
			m.Revision, input.Targets)
		if err != nil {
			return m, fmt.Errorf("insert endpoint migration targets: %w", err)
		}
		if tag.RowsAffected() != int64(len(input.Targets)) {
			return m, ErrEndpointMigrationTargets
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return m, fmt.Errorf("commit endpoint migration: %w", err)
	}
	m.Targets = make([]model.EndpointMigrationTarget, 0, len(input.Targets))
	for _, sn := range input.Targets {
		m.Targets = append(m.Targets, model.EndpointMigrationTarget{SN: sn, Status: "pending", UpdatedAt: m.CreatedAt})
	}
	return m, nil
}

func (r *EndpointMigrationRepository) Latest(ctx context.Context, scope, sn string) (model.EndpointMigration, error) {
	if scope == "app" {
		return scanEndpointMigration(r.db.QueryRow(ctx, `SELECT `+endpointMigrationColumns+`
			FROM endpoint_migrations m WHERE m.scope = 'app' ORDER BY m.revision DESC LIMIT 1`))
	}
	return scanEndpointMigration(r.db.QueryRow(ctx, `SELECT `+endpointMigrationColumns+`
		FROM endpoint_migration_targets t JOIN endpoint_migrations m USING (revision)
		WHERE t.sn = $1 ORDER BY m.revision DESC LIMIT 1`, sn))
}

func (r *EndpointMigrationRepository) List(ctx context.Context) ([]model.EndpointMigration, error) {
	rows, err := r.db.Query(ctx, `SELECT `+endpointMigrationColumns+`, COALESCE(
		(SELECT jsonb_agg(jsonb_build_object('sn', t.sn, 'status', t.status, 'updated_at', t.updated_at) ORDER BY t.sn)
		 FROM endpoint_migration_targets t WHERE t.revision = m.revision), '[]'::jsonb)
		FROM endpoint_migrations m ORDER BY revision DESC LIMIT 20`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make([]model.EndpointMigration, 0)
	for rows.Next() {
		var m model.EndpointMigration
		var targets []byte
		if err := rows.Scan(&m.Revision, &m.Scope, &m.APIBaseURL, &m.MQTTHost, &m.MQTTPort, &m.AppPercent,
			&m.CreatedBy, &m.CreatedAt, &m.PausedAt, &targets); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(targets, &m.Targets); err != nil {
			return nil, err
		}
		result = append(result, m)
	}
	return result, rows.Err()
}

func (r *EndpointMigrationRepository) Pause(ctx context.Context, revision int32, actor int64) (model.EndpointMigration, error) {
	return scanEndpointMigration(r.db.QueryRow(ctx, `UPDATE endpoint_migrations m
		SET paused_by = COALESCE(paused_by, $2), paused_at = COALESCE(paused_at, now())
		WHERE revision = $1 RETURNING `+endpointMigrationColumns, revision, actor))
}
