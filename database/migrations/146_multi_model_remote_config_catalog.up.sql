-- Add the CVTE Modbus 2KU, 3KU and 12KU panels and the L10 direct-panel catalog.
-- These rows describe the settings UI. Only the existing model commands permit writes.
WITH settings(param_key, group_code, sub_group, control_type, unit, scale, sort_order, enum_map) AS (VALUES
    ('set_modbus_3ku_battery_mode', 'hybrid', 'battery', 'enum', '', 1, 260, '{"0":"AGM","1":"Flooded","2":"Lithium","3":"Gel","4":"Custom"}'::jsonb),
    ('set_modbus_charge_function', 'hybrid', 'charge', 'enum', '', 1, 261, '{"0":"charging_allowed","1":"charging_stopped"}'::jsonb),
    ('set_modbus_temperature_derating', 'application', 'system', 'enum', '', 1, 262, '{"0":"standard","1":"charge_priority"}'::jsonb),
    ('set_modbus_low_soc_alarm', 'hybrid', 'soc', 'number', '%', 1, 263, NULL::jsonb),
    ('set_l10_socket_s_soc', 'hybrid', 'socket', 'number', '%', 1, 300, NULL::jsonb),
    ('set_l10_socket_a_soc', 'hybrid', 'socket', 'number', '%', 1, 301, NULL::jsonb),
    ('set_l10_socket_b_soc', 'hybrid', 'socket', 'number', '%', 1, 302, NULL::jsonb),
    ('set_l10_socket_manual', 'application', 'socket', 'number', '', 1, 303, NULL::jsonb),
    ('set_l10_socket_control', 'application', 'socket', 'number', '', 1, 304, NULL::jsonb),
    ('set_l10_soc_recover_gap', 'hybrid', 'battery', 'number', '%', 1, 305, NULL::jsonb),
    ('set_l10_bms_protocol', 'hybrid', 'bms', 'number', '', 1, 306, NULL::jsonb),
    ('set_l10_generator_rated_power', 'hybrid', 'gen', 'number', 'W', 1, 307, NULL::jsonb),
    ('set_l10_generator_balance', 'hybrid', 'gen', 'boolean', '', 1, 308, NULL::jsonb),
    ('set_l10_generator_schedule_1_start_low', 'hybrid', 'schedule', 'number', '', 1, 309, NULL::jsonb),
    ('set_l10_generator_schedule_1_start_high', 'hybrid', 'schedule', 'number', '', 1, 310, NULL::jsonb),
    ('set_l10_generator_schedule_1_end_low', 'hybrid', 'schedule', 'number', '', 1, 311, NULL::jsonb),
    ('set_l10_generator_schedule_1_end_high', 'hybrid', 'schedule', 'number', '', 1, 312, NULL::jsonb),
    ('set_l10_generator_schedule_2_start_low', 'hybrid', 'schedule', 'number', '', 1, 313, NULL::jsonb),
    ('set_l10_generator_schedule_2_start_high', 'hybrid', 'schedule', 'number', '', 1, 314, NULL::jsonb),
    ('set_l10_generator_schedule_2_end_low', 'hybrid', 'schedule', 'number', '', 1, 315, NULL::jsonb),
    ('set_l10_generator_schedule_2_end_high', 'hybrid', 'schedule', 'number', '', 1, 316, NULL::jsonb),
    ('set_l10_output_schedule_1_start_low', 'application', 'schedule', 'number', '', 1, 317, NULL::jsonb),
    ('set_l10_output_schedule_1_start_high', 'application', 'schedule', 'number', '', 1, 318, NULL::jsonb),
    ('set_l10_output_schedule_1_end_low', 'application', 'schedule', 'number', '', 1, 319, NULL::jsonb),
    ('set_l10_output_schedule_1_end_high', 'application', 'schedule', 'number', '', 1, 320, NULL::jsonb),
    ('set_l10_output_schedule_2_start_low', 'application', 'schedule', 'number', '', 1, 321, NULL::jsonb),
    ('set_l10_output_schedule_2_start_high', 'application', 'schedule', 'number', '', 1, 322, NULL::jsonb),
    ('set_l10_output_schedule_2_end_low', 'application', 'schedule', 'number', '', 1, 323, NULL::jsonb),
    ('set_l10_output_schedule_2_end_high', 'application', 'schedule', 'number', '', 1, 324, NULL::jsonb),
    ('set_l10_agm_bulk_voltage', 'hybrid', 'battery', 'number', 'V', 0.1, 325, NULL::jsonb),
    ('set_l10_flooded_bulk_voltage', 'hybrid', 'battery', 'number', 'V', 0.1, 326, NULL::jsonb),
    ('set_l10_user_lead_bulk_voltage', 'hybrid', 'battery', 'number', 'V', 0.1, 327, NULL::jsonb),
    ('set_l10_agm_float_voltage', 'hybrid', 'battery', 'number', 'V', 0.1, 328, NULL::jsonb),
    ('set_l10_flooded_float_voltage', 'hybrid', 'battery', 'number', 'V', 0.1, 329, NULL::jsonb),
    ('set_l10_lithium_float_voltage', 'hybrid', 'battery', 'number', 'V', 0.1, 330, NULL::jsonb),
    ('set_l10_user_lead_float_voltage', 'hybrid', 'battery', 'number', 'V', 0.1, 331, NULL::jsonb),
    ('set_l10_user_lfp_float_voltage', 'hybrid', 'battery', 'number', 'V', 0.1, 332, NULL::jsonb),
    ('set_l10_user_nmc_float_voltage', 'hybrid', 'battery', 'number', 'V', 0.1, 333, NULL::jsonb),
    ('set_l10_agm_cutoff_voltage', 'hybrid', 'battery', 'number', 'V', 0.1, 334, NULL::jsonb),
    ('set_l10_flooded_cutoff_voltage', 'hybrid', 'battery', 'number', 'V', 0.1, 335, NULL::jsonb),
    ('set_l10_lithium_cutoff_voltage', 'hybrid', 'battery', 'number', 'V', 0.1, 336, NULL::jsonb),
    ('set_l10_user_lead_cutoff_voltage', 'hybrid', 'battery', 'number', 'V', 0.1, 337, NULL::jsonb),
    ('set_l10_user_lfp_cutoff_voltage', 'hybrid', 'battery', 'number', 'V', 0.1, 338, NULL::jsonb),
    ('set_l10_user_nmc_cutoff_voltage', 'hybrid', 'battery', 'number', 'V', 0.1, 339, NULL::jsonb),
    ('set_l10_ac_charge_max_soc', 'hybrid', 'charge', 'number', '%', 1, 340, NULL::jsonb),
    ('set_l10_ac_charge_max_voltage', 'hybrid', 'charge', 'number', 'V', 0.1, 341, NULL::jsonb)
)
INSERT INTO device_config_schema (
    param_key, group_code, sub_group, control_type, unit, scale, sort_order,
    enum_map, display_name_key, permission_code
)
SELECT param_key, group_code, sub_group, control_type, NULLIF(unit, ''), scale,
       sort_order, enum_map, 'config.' || param_key, 'devices:control'
FROM settings
ON CONFLICT (param_key) DO NOTHING;

WITH modbus_models(model_code) AS (VALUES ('PWR2KH12H1'), ('3KU'), ('12KU')),
modbus_base AS (
    SELECT entry.key AS param_key, entry.value AS access
    FROM device_models m
    CROSS JOIN LATERAL jsonb_each_text(m.specifications->'panel_config_catalog') entry
    WHERE m.model_code = '6KU'
), modbus_catalog AS (
    SELECT models.model_code, base.param_key,
           CASE
               WHEN models.model_code = 'PWR2KH12H1'
                    AND base.param_key = 'set_modbus_battery_presence_detection' THEN 'panel_only'
               WHEN models.model_code = '3KU'
                    AND base.param_key = 'set_modbus_output2_duration' THEN 'panel_only'
               ELSE base.access
           END AS access
    FROM modbus_models models CROSS JOIN modbus_base base
    WHERE (models.model_code = '12KU' OR base.param_key NOT IN
        ('set_modbus_parallel_mode', 'set_modbus_parallel_id', 'set_modbus_parallel_no_battery'))
      AND (models.model_code = 'PWR2KH12H1' OR base.param_key <> 'set_modbus_battery_presence_detection')
      AND (models.model_code <> '3KU' OR base.param_key NOT IN (
        'set_modbus_battery_mode', 'set_modbus_generator_rated_power', 'set_modbus_generator_max_power',
        'clear_modbus_generator_alarm', 'set_modbus_bms_address', 'set_modbus_output2_cutoff_soc',
        'set_max_discharge_current'))
    UNION ALL VALUES
        ('3KU', 'set_modbus_3ku_battery_mode', 'readback'),
        ('3KU', 'set_modbus_charge_function', 'panel_only'),
        ('3KU', 'set_modbus_temperature_derating', 'panel_only'),
        ('PWR2KH12H1', 'set_modbus_low_soc_alarm', 'panel_only')
), l10_reported(param_key) AS (
    SELECT unnest(ARRAY[
    'set_output_priority', 'set_max_charge_current', 'set_ac_volt_range',
    'set_battery_capacity', 'set_battery_type', 'set_overload_restart',
    'set_high_temp_restart', 'set_output_voltage', 'set_output_frequency',
    'set_master_slave', 'set_ac_charge_current', 'set_low_volt_return_utl',
    'set_high_volt_return_bat', 'set_charge_priority', 'set_alarm_control',
    'set_backlight_ctrl', 'set_power_shutdown_alarm', 'set_overload_use_city_power',
    'set_max_discharge_current', 'set_max_chg_curr', 'set_recover_threshold_volt',
    'set_solar_power_balance', 'set_ac_output_mode', 'set_li_bat_material',
    'set_cell_serial_lifepo4', 'set_cell_serial_li_nmc', 'set_equalize_enable',
    'set_equalize_voltage', 'set_equalize_time', 'set_equalize_timeout',
    'set_equalize_interval', 'set_equalize_activate', 'set_charge_time',
    'set_close_charge_time', 'set_gen_start_voltage', 'set_gen_stop_voltage',
    'set_soc_back_utl', 'set_soc_back_bat', 'set_soc_back_gen', 'set_soc_close_gen',
    'set_soc_cutoff', 'set_buzzer'
    ]::text[])
), l10_catalog AS (
    SELECT 'CS-L10-6K2' AS model_code, param_key,
           CASE WHEN param_key = 'set_equalize_activate' THEN 'panel_action' ELSE 'readback' END AS access
    FROM l10_reported
    UNION ALL
    SELECT 'CS-L10-6K2', param_key, 'panel_only'
    FROM device_config_schema
    WHERE param_key IN (
        'set_l10_socket_s_soc',
        'set_l10_socket_a_soc',
        'set_l10_socket_b_soc',
        'set_l10_socket_manual',
        'set_l10_socket_control',
        'set_l10_soc_recover_gap',
        'set_l10_bms_protocol',
        'set_l10_generator_rated_power',
        'set_l10_generator_balance',
        'set_l10_generator_schedule_1_start_low',
        'set_l10_generator_schedule_1_start_high',
        'set_l10_generator_schedule_1_end_low',
        'set_l10_generator_schedule_1_end_high',
        'set_l10_generator_schedule_2_start_low',
        'set_l10_generator_schedule_2_start_high',
        'set_l10_generator_schedule_2_end_low',
        'set_l10_generator_schedule_2_end_high',
        'set_l10_output_schedule_1_start_low',
        'set_l10_output_schedule_1_start_high',
        'set_l10_output_schedule_1_end_low',
        'set_l10_output_schedule_1_end_high',
        'set_l10_output_schedule_2_start_low',
        'set_l10_output_schedule_2_start_high',
        'set_l10_output_schedule_2_end_low',
        'set_l10_output_schedule_2_end_high',
        'set_l10_agm_bulk_voltage',
        'set_l10_flooded_bulk_voltage',
        'set_l10_user_lead_bulk_voltage',
        'set_l10_agm_float_voltage',
        'set_l10_flooded_float_voltage',
        'set_l10_lithium_float_voltage',
        'set_l10_user_lead_float_voltage',
        'set_l10_user_lfp_float_voltage',
        'set_l10_user_nmc_float_voltage',
        'set_l10_agm_cutoff_voltage',
        'set_l10_flooded_cutoff_voltage',
        'set_l10_lithium_cutoff_voltage',
        'set_l10_user_lead_cutoff_voltage',
        'set_l10_user_lfp_cutoff_voltage',
        'set_l10_user_nmc_cutoff_voltage',
        'set_l10_ac_charge_max_soc',
        'set_l10_ac_charge_max_voltage'
    )
), catalogs AS (
    SELECT model_code, jsonb_object_agg(param_key, access) AS settings
    FROM (
        SELECT * FROM modbus_catalog
        UNION ALL
        SELECT * FROM l10_catalog
    ) items
    GROUP BY model_code
)
UPDATE device_models m
SET specifications = COALESCE(m.specifications, '{}'::jsonb)
    || jsonb_build_object('panel_config_catalog', catalogs.settings)
FROM catalogs
WHERE m.model_code = catalogs.model_code AND m.is_active AND m.lifecycle_status <> 'retired';
