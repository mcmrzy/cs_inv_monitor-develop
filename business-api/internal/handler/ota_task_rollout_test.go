package handler

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestOTATaskRolloutDefaultsOnlyWhenOmitted(t *testing.T) {
	for raw, want := range map[string]int{"": 100, "1": 1, "25": 25, "100": 100} {
		got, err := taskRolloutPercent(json.RawMessage(raw))
		require.NoError(t, err)
		require.Equal(t, want, got)
	}
	for _, raw := range []string{"0", "null", "-1", "101", "0.5", `"15"`} {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		body := fmt.Sprintf(`{"task_type":"single","firmware_id":11,"device_sns":["device"],"rollout_percent":%s}`, raw)
		c.Request = httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
		(&OTAHandler{}).CreateUpgradeTask(c)
		require.Equal(t, http.StatusBadRequest, w.Code, raw)
	}
}
