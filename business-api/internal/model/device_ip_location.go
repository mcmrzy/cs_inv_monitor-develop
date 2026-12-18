package model

import "time"

// DeviceIPLocation is the device-reported egress-IP estimate, kept separately
// from user-entered station coordinates and addresses.
type DeviceIPLocation struct {
	DeviceSN  string    `json:"device_sn"`
	PublicIP  string    `json:"public_ip"`
	City      string    `json:"city"`
	Latitude  float64   `json:"latitude"`
	Longitude float64   `json:"longitude"`
	Source    string    `json:"source"`
	UpdatedAt time.Time `json:"updated_at"`
}
