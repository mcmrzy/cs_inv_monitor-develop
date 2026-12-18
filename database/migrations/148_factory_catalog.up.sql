ALTER TABLE device_models ADD COLUMN IF NOT EXISTS factory_catalog_revision BIGINT NOT NULL DEFAULT 0;
