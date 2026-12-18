-- Only 6KU / 6KU Parallel with independently identified 0.6.19 panels.
-- The 5 marker-only commands must never manufacture a reported value.
WITH stepped(code, lo, hi, increment, unit) AS (VALUES
  ('set_max_charge_current', 10, 120, 10, 'A'),
  ('set_ac_charge_current', 10, 120, 10, 'A'),
  ('set_max_discharge_current', 10, 130, 5, 'A'),
  ('set_equalize_time', 0, 900, 60, 'min')
), choices AS (
  SELECT code, jsonb_build_object('type','integer','min',lo,'max',hi,'unit',unit,
      'enum',jsonb_agg(v ORDER BY v)) AS arg,
      jsonb_object_agg(v::text,v::text || ' ' || unit) AS labels
  FROM stepped CROSS JOIN LATERAL generate_series(lo,hi,increment) AS n(v)
  GROUP BY code,lo,hi,unit
  UNION ALL VALUES
    ('set_modbus_battery_mode','{"type":"integer","min":0,"max":4,"enum":[0,1,2,3,4]}'::jsonb,
       '{"0":"AGM","1":"Flooded","2":"NMC","3":"LiFePO4","4":"Custom"}'::jsonb),
    ('set_equalize_enable','{"type":"boolean"}',NULL),
    ('set_equalize_voltage','{"type":"number","min":48,"max":60,"unit":"V"}',NULL),
    ('set_equalize_interval','{"type":"integer","min":1,"max":90,"unit":"day"}',NULL),
    ('set_low_volt_return_utl','{"type":"number","min":40,"max":52,"unit":"V"}',NULL),
    ('set_high_volt_return_bat','{"type":"number","min":46,"max":58,"unit":"V"}',NULL),
    ('set_modbus_battery_low_alarm_voltage','{"type":"number","min":41.2,"max":54,"unit":"V"}',NULL),
    ('set_modbus_battery_cv_voltage','{"type":"number","min":48,"max":60,"unit":"V"}',NULL),
    ('set_modbus_battery_float_voltage','{"type":"number","min":48,"max":60,"unit":"V"}',NULL)
)
INSERT INTO device_model_commands (
  model_id,command_code,display_name_key,parameter_schema,timeout_seconds,risk_level,
  requires_online,config_domain,operation_kind,permission_code,confirmation_mode,min_firmware,ui_schema
)
SELECT m.id, c.code, 'config.' || c.code, jsonb_build_object('args',
    jsonb_build_array(c.arg || '{"key":"value"}'::jsonb)),30,2,true,'hybrid','write',
    'devices:control','modal','0.6.19-modbus-full',
    jsonb_strip_nulls(jsonb_build_object('six_ku_battery_v1',true,'config_enum',c.labels,
      'config_validation','{}'::jsonb,
      'config_visibility', CASE WHEN c.code LIKE 'set_equalize_%'
          THEN '{"param":"set_modbus_battery_mode","in":[0,1]}'::jsonb ELSE '{}'::jsonb END,
      'readback', CASE WHEN c.code IN ('set_max_charge_current','set_ac_charge_current',
          'set_max_discharge_current','set_low_volt_return_utl','set_high_volt_return_bat')
          THEN 'receipt_only' ELSE 'actual' END))
FROM device_models m CROSS JOIN choices c
WHERE m.model_code='6KU' AND m.is_active AND m.lifecycle_status!='retired'
ON CONFLICT (model_id,command_code) DO NOTHING;
