package repository

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"inv-api-server/internal/model"
)

type DeviceIPLocationDB interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
	QueryRow(context.Context, string, ...any) pgx.Row
}
type DeviceIPLocationRepository struct{ db DeviceIPLocationDB }

func NewDeviceIPLocationRepository(db DeviceIPLocationDB) *DeviceIPLocationRepository {
	return &DeviceIPLocationRepository{db: db}
}
func (r *DeviceIPLocationRepository) Save(ctx context.Context, location model.DeviceIPLocation) error {
	if r.db == nil {
		return errors.New("location storage unavailable")
	}
	tag, err := r.db.Exec(ctx, `INSERT INTO device_ip_locations(device_sn,public_ip,city,latitude,longitude,source,updated_at)
 SELECT sn,$2::inet,$3,$4,$5,'device-public-ip',NOW() FROM devices WHERE sn=$1 AND deleted_at IS NULL
 ON CONFLICT(device_sn) DO UPDATE SET public_ip=EXCLUDED.public_ip,city=EXCLUDED.city,
 latitude=EXCLUDED.latitude,longitude=EXCLUDED.longitude,source=EXCLUDED.source,updated_at=NOW()`, location.DeviceSN, location.PublicIP, location.City, location.Latitude, location.Longitude)
	if err != nil {
		return fmt.Errorf("save device IP location: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return errors.New("device unavailable for location report")
	}
	return nil
}
func (r *DeviceIPLocationRepository) Get(ctx context.Context, sn string) (*model.DeviceIPLocation, error) {
	if r.db == nil {
		return nil, errors.New("location storage unavailable")
	}
	out := new(model.DeviceIPLocation)
	err := r.db.QueryRow(ctx, `SELECT device_sn,host(public_ip),city,latitude,longitude,source,updated_at
 FROM device_ip_locations WHERE device_sn=$1`, sn).Scan(&out.DeviceSN, &out.PublicIP, &out.City, &out.Latitude, &out.Longitude, &out.Source, &out.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read device IP location: %w", err)
	}
	return out, nil
}
