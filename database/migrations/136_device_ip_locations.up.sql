-- Device egress-IP estimates are separate from manually entered station data.
CREATE TABLE IF NOT EXISTS device_ip_locations (
    device_sn VARCHAR(64) PRIMARY KEY REFERENCES devices(sn) ON DELETE CASCADE,
    public_ip INET NOT NULL,
    city VARCHAR(64) NOT NULL CHECK (length(city)>0),
    latitude DOUBLE PRECISION NOT NULL CHECK (latitude BETWEEN -90 AND 90),
    longitude DOUBLE PRECISION NOT NULL CHECK (longitude BETWEEN -180 AND 180),
    source VARCHAR(32) NOT NULL DEFAULT 'device-public-ip',
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
COMMENT ON TABLE device_ip_locations IS 'Device-reported public-IP city estimate; never replaces station address';
