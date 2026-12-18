package handler

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"inv-api-server/internal/model"
	"inv-api-server/pkg/apkdelta"
	"inv-api-server/pkg/logger"

	"go.uber.org/zap"
)

type appDelta struct {
	BaseVersionCode int    `json:"base_version_code"`
	BaseSHA256      string `json:"base_sha256"`
	TargetSHA256    string `json:"target_sha256"`
	FileSHA256      string `json:"file_sha256"`
	FileSize        int    `json:"file_size"`
	DownloadURL     string `json:"download_url"`
}

// Bound the memory used for old/new APKs during concurrent uploads.
var appDeltaBuildSlot = make(chan struct{}, 1)

func apkVersionFile(version *model.AppVersion) string {
	name := version.FileName
	if !strings.HasSuffix(name, ".apk") || name != filepath.Base(name) || strings.ContainsAny(name, `/\`) {
		return ""
	}
	return name
}

func appDeltaName(target string, from int) string {
	return target + ".from-" + strconv.Itoa(from) + ".csad"
}

func digestHex(data []byte) string {
	digest := sha256.Sum256(data)
	return hex.EncodeToString(digest[:])
}

func isSHA256(value string) bool {
	_, err := hex.DecodeString(value)
	return len(value) == 64 && err == nil
}

func readBoundedAPK(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(io.LimitReader(f, apkdelta.MaxPackageSize+1))
}

func writeAppDeltaFile(dir, name string, data []byte) error {
	file, err := os.CreateTemp(dir, ".app-delta-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	_, writeErr := file.Write(data)
	closeErr := file.Close()
	if writeErr != nil {
		return writeErr
	}
	if closeErr != nil {
		return closeErr
	}
	if err = os.Chmod(file.Name(), 0644); err != nil {
		return err
	}
	return os.Rename(file.Name(), filepath.Join(dir, name))
}

func (h *OTAHandler) buildAppDeltas(ctx context.Context, target *model.AppVersion, dir string) {
	if target.FileSize > apkdelta.MaxPackageSize || target.FileSize < apkdelta.BlockSize {
		return
	}
	select {
	case appDeltaBuildSlot <- struct{}{}:
		defer func() { <-appDeltaBuildSlot }()
	default:
		return
	}
	versions, err := h.otaService.ListAppVersions(ctx, "android")
	if err != nil {
		logger.Warn("List APK bases for delta failed", zap.Error(err))
		return
	}
	targetFile := apkVersionFile(target)
	if targetFile == "" {
		return
	}
	next, err := readBoundedAPK(filepath.Join(dir, targetFile))
	if err != nil || int64(len(next)) != target.FileSize || digestHex(next) != target.FileSHA256 {
		return
	}
	seen := make(map[int]bool, 2)
	for _, old := range versions {
		if len(seen) >= 2 || ctx.Err() != nil {
			break
		}
		baseFile := apkVersionFile(&old)
		if old.VersionCode <= 0 || old.VersionCode >= target.VersionCode || seen[old.VersionCode] || old.IsRolledBack ||
			old.PackageName != target.PackageName || old.FileSize > apkdelta.MaxPackageSize || old.FileSize < apkdelta.BlockSize ||
			baseFile == "" || !isSHA256(old.FileSHA256) {
			continue
		}
		seen[old.VersionCode] = true
		base, err := readBoundedAPK(filepath.Join(dir, baseFile))
		if err != nil || int64(len(base)) != old.FileSize || digestHex(base) != old.FileSHA256 {
			continue
		}
		patch := apkdelta.Build(ctx, base, next)
		if len(patch) == 0 {
			continue
		}
		name := appDeltaName(targetFile, old.VersionCode)
		meta := appDelta{BaseVersionCode: old.VersionCode, BaseSHA256: old.FileSHA256, TargetSHA256: target.FileSHA256,
			FileSize: len(patch), FileSHA256: digestHex(patch)}
		encoded, _ := json.Marshal(meta)
		err = writeAppDeltaFile(dir, name, patch)
		if err == nil {
			err = writeAppDeltaFile(dir, name+".json", encoded)
		}
		if err != nil {
			logger.Warn("Write APK delta failed", zap.Int("base_version", old.VersionCode), zap.Int("target_version", target.VersionCode), zap.Error(err))
		}
	}
}

func loadAppDelta(dir string, target *model.AppVersion, from int) *appDelta {
	file := apkVersionFile(target)
	if from <= 0 || from >= target.VersionCode || file == "" || !isSHA256(target.FileSHA256) || target.FileSize > apkdelta.MaxPackageSize {
		return nil
	}
	name := appDeltaName(file, from)
	info, err := os.Stat(filepath.Join(dir, name+".json"))
	if err != nil || !info.Mode().IsRegular() || info.Size() > 4096 {
		return nil
	}
	data, err := os.ReadFile(filepath.Join(dir, name+".json"))
	var meta appDelta
	if err != nil || json.Unmarshal(data, &meta) != nil || meta.BaseVersionCode != from || meta.TargetSHA256 != target.FileSHA256 ||
		!isSHA256(meta.BaseSHA256) || !isSHA256(meta.FileSHA256) || meta.FileSize <= 0 || int64(meta.FileSize) >= target.FileSize*4/5 {
		return nil
	}
	patch, err := os.Stat(filepath.Join(dir, name))
	if err != nil || !patch.Mode().IsRegular() || patch.Size() != int64(meta.FileSize) {
		return nil
	}
	meta.DownloadURL = "/firmware/" + appPackageSubdir + "/" + name
	return &meta
}
