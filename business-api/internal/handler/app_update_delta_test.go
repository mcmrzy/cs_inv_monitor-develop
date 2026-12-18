package handler

import (
	"encoding/json"
	"testing"

	"inv-api-server/internal/model"

	"github.com/stretchr/testify/require"
)

func TestLoadAppDeltaForExactRelease(t *testing.T) {
	dir := t.TempDir()
	target := &model.AppVersion{VersionCode: 51, FileName: "app-51.apk", FileSize: 200, FileSHA256: digestHex([]byte("target"))}
	patch := []byte("patch")
	file := appDeltaName(target.FileName, 50)
	meta := appDelta{BaseVersionCode: 50, BaseSHA256: digestHex([]byte("base")), TargetSHA256: target.FileSHA256,
		FileSHA256: digestHex(patch), FileSize: len(patch)}
	data, err := json.Marshal(meta)
	require.NoError(t, err)
	require.NoError(t, writeAppDeltaFile(dir, file+".json", data))
	require.Nil(t, loadAppDelta(dir, target, 50), "an interrupted publish has no patch")
	require.NoError(t, writeAppDeltaFile(dir, file, patch))
	advertised := loadAppDelta(dir, target, 50)
	require.NotNil(t, advertised)
	require.Equal(t, "/firmware/apps/android/"+file, advertised.DownloadURL)
	require.Nil(t, loadAppDelta(dir, target, 49))
	target.FileSHA256 = digestHex([]byte("different target"))
	require.Nil(t, loadAppDelta(dir, target, 50))
}
