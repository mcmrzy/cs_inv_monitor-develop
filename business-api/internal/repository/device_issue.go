package repository

// Only fixed SQL fragments are used here. Count and page use the same scoped predicate.
func DeviceIssueClause(issue string) string {
	switch issue {
	case "no_data":
		return ` AND d.status IN (1,2) AND NOT EXISTS (SELECT 1 FROM v_device_latest l WHERE l.device_sn=d.sn AND l.updated_at BETWEEN now()-interval '5 minutes' AND now()+interval '1 minute')`
	case "long_offline":
		return ` AND d.status=0 AND COALESCE(d.last_online_at,d.created_at)<now()-interval '7 days'`
	case "model":
		return ` AND (dm.id IS NULL OR (upper(trim(COALESCE(d.reported_model,''))) NOT IN ('','CS-MB-PANEL') AND upper(trim(d.reported_model))<>upper(trim(dm.model_code)) AND NOT (upper(trim(d.reported_model)) IN ('2KU','PWR2KH12H1') AND upper(trim(dm.model_code)) IN ('2KU','PWR2KH12H1'))))`
	case "ota_failed":
		return ` AND (SELECT u.status FROM device_upgrades u WHERE u.device_sn=d.sn ORDER BY u.created_at DESC,u.id DESC LIMIT 1)='failed'`
	case "flapping":
		return ` AND EXISTS (SELECT 1 FROM notifications n WHERE n.device_sn=d.sn AND n.notify_type='device_offline' AND n.created_at>=now()-interval '24 hours' GROUP BY n.device_sn HAVING count(DISTINCT n.created_at)>=3)`
	case "firmware":
		// Candidate only. The OTA service still checks board matching and rollback policy.
		return ` AND EXISTS (SELECT 1 FROM firmware_versions f WHERE ` + firmwareModelSQL("f", "COALESCE(dm.model_code,d.model)") + `
 AND f.target_chip='esp' AND f.status=1 AND f.release_status='published' AND f.rollout_type='all' AND f.rollout_percent=100
 AND (regexp_match(f.version,'^[vV]?([0-9]{1,8})[.]([0-9]{1,8})[.]([0-9]{1,8})(?:-|$)'))::int[] >
 (regexp_match(d.firmware_esp,'^[vV]?([0-9]{1,8})[.]([0-9]{1,8})[.]([0-9]{1,8})(?:-|$)'))::int[])`
	}
	return ""
}
