package repository

import (
	"context"
	"time"
)

type EnergyAdviceLoadHour struct {
	Start time.Time
	KW    float64
}

// EnergyAdviceLoadHistory preserves the distinction between a measured zero
// load and an hour with missing or sparse output-power samples.
func (r *DeviceRepository) EnergyAdviceLoadHistory(ctx context.Context, sn string, since, until time.Time) ([]EnergyAdviceLoadHour, error) {
	rows, err := r.db.Query(ctx, `SELECT bucket, avg_ac_power / 1000.0
		FROM device_telemetry_hour
		WHERE device_sn = $1 AND bucket >= $2 AND bucket < $3
		  AND online_minutes >= 45 AND avg_ac_power >= 0 AND avg_ac_power < 'Infinity'::float8
		ORDER BY bucket`, sn, since, until)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []EnergyAdviceLoadHour
	for rows.Next() {
		var hour EnergyAdviceLoadHour
		if err := rows.Scan(&hour.Start, &hour.KW); err != nil {
			return nil, err
		}
		result = append(result, hour)
	}
	return result, rows.Err()
}

type SolarOverlap struct {
	Start time.Time
	KWh   float64
}

// Estimate only self-consumption in measured hours, without credit for exports or missing periods.
func (r *DeviceRepository) SolarOverlapHistory(ctx context.Context, sn string, start, end time.Time) ([]SolarOverlap, error) {
	rows, err := r.db.Query(ctx, `SELECT bucket,least(avg_ac_power,avg_pv_power)*online_minutes/60000.0
 FROM device_telemetry_hour WHERE device_sn=$1 AND bucket >= $2 AND bucket+interval '1 hour'<=$3 AND online_minutes BETWEEN 45 AND 60
 AND avg_ac_power>=0 AND avg_pv_power>=0 AND avg_ac_power<'Infinity'::float8 AND avg_pv_power<'Infinity'::float8`, sn, start, end)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SolarOverlap
	for rows.Next() {
		var item SolarOverlap
		if err := rows.Scan(&item.Start, &item.KWh); err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}
