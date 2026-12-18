package service

import (
	"context"
	"errors"
	"math"
	"net/netip"
	"strings"
	"unicode"
	"unicode/utf8"

	"inv-api-server/internal/model"
)

type DeviceIPLocationStore interface {
	Save(context.Context, model.DeviceIPLocation) error
	Get(context.Context, string) (*model.DeviceIPLocation, error)
}
type DeviceLocationService struct{ store DeviceIPLocationStore }

func NewDeviceLocationService(store DeviceIPLocationStore) *DeviceLocationService {
	return &DeviceLocationService{store: store}
}
func ValidDeviceIPLocation(location model.DeviceIPLocation) bool {
	ip, err := netip.ParseAddr(location.PublicIP)
	ip = ip.Unmap()
	if err != nil || !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsUnspecified() {
		return false
	}
	if ip.Is4() {
		a := ip.As4()
		if a[0] == 0 || a[0] >= 224 || (a[0] == 100 && a[1] >= 64 && a[1] <= 127) {
			return false
		}
	}
	if location.City == "" || len(location.City) > 64 || strings.TrimSpace(location.City) != location.City || !utf8.ValidString(location.City) ||
		math.IsNaN(location.Latitude) || math.IsInf(location.Latitude, 0) || location.Latitude < -90 || location.Latitude > 90 ||
		math.IsNaN(location.Longitude) || math.IsInf(location.Longitude, 0) || location.Longitude < -180 || location.Longitude > 180 {
		return false
	}
	for _, c := range location.City {
		if unicode.IsControl(c) {
			return false
		}
	}
	return true
}
func (s *DeviceLocationService) Report(ctx context.Context, location model.DeviceIPLocation) error {
	if !ValidDeviceIPLocation(location) || location.DeviceSN == "" {
		return errors.New("invalid device IP location")
	}
	location.Source = "device-public-ip"
	if s.store == nil {
		return errors.New("location storage unavailable")
	}
	return s.store.Save(ctx, location)
}
func (s *DeviceLocationService) Get(ctx context.Context, sn string) (*model.DeviceIPLocation, error) {
	if s.store == nil {
		return nil, errors.New("location storage unavailable")
	}
	return s.store.Get(ctx, sn)
}
