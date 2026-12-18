package handler

import (
	"os"
	"testing"

	"github.com/stretchr/testify/require"
	"inv-api-server/internal/otarelease"
)

func TestUnifiedPanelUploadRejectsIncompatibleImages(t *testing.T) {
	for _, tc := range []struct{ chip, version string }{
		{"esp", "0.6.21-modbus-full"}, {"esp", "0.6.72-modbus-unified"},
		{"arm", "0.6.72-modbus-unified"}, {"dsp", "1.0.0"}, {"bms", "1.2.3"},
	} {
		t.Run(tc.chip+"-"+tc.version, func(t *testing.T) {
			req := multipartRequest(t, "/ota/firmware", map[string]string{"model": otarelease.UnifiedScope, "target_chip": tc.chip, "version": tc.version}, "test.bin", buildESPImage(t, tc.version))
			c, w := newUploadTestContext(t, req)
			(&OTAHandler{}).CreateFirmware(c)
			code, _ := decodeCodeAndMessage(t, w)
			require.Equal(t, 400, code)
			root := os.Getenv("FIRMWARE_DATA_DIR")
			require.Empty(t, stagingEntries(t, root))
			files, err := os.ReadDir(root)
			require.NoError(t, err)
			for _, file := range files {
				require.Equal(t, stagingDirName, file.Name())
			}
		})
	}
}
