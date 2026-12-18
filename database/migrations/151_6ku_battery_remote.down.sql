DELETE FROM device_model_commands c USING device_models m
WHERE m.id=c.model_id AND m.model_code='6KU'
  AND c.min_firmware='0.6.19-modbus-full'
  AND c.ui_schema @> '{"six_ku_battery_v1":true}'::jsonb;
