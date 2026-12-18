package handler

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

func TestFactoryCatalogRejectsMissingTokenAndInvalidModel(t *testing.T) {
	router := gin.New()
	router.POST("/factory", (&ModelHandler{}).SyncFactoryModel("catalog-test-secret"))
	for _, tt := range []struct {
		token string
		want  int
	}{
		{"", http.StatusUnauthorized},
		{"service-key-for-another-app", http.StatusUnauthorized},
		{"catalog-test-secret", http.StatusBadRequest},
	} {
		req := httptest.NewRequest(http.MethodPost, "/factory", strings.NewReader(`{"code":"invalid","kind":"inverter","name":"Invalid","revision":1}`))
		req.Header.Set(factoryCatalogHeader, tt.token)
		req.Header.Set("Content-Type", "application/json")
		out := httptest.NewRecorder()
		router.ServeHTTP(out, req)
		if out.Code != tt.want {
			t.Fatalf("got HTTP %d, want %d: %s", out.Code, tt.want, out.Body.String())
		}
	}
}

func TestFactoryCatalogReadUsesScopedCredentialsAndPreservesAttachment(t *testing.T) {
	const id = "a19492c092374421a78be09887ae2913"
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get(factoryCatalogHeader) != "catalog-test-secret" || r.URL.Path != "/factory/api/catalog/bridge-file" || r.URL.Query().Get("id") != id {
			t.Error("unexpected factory catalog request")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Disposition", `attachment; filename="bom.csv"`)
		_, _ = w.Write([]byte("part,qty\nC0603,10\n"))
	}))
	defer upstream.Close()
	router := gin.New()
	router.GET("/files/:fileId", FactoryCatalogRead(upstream.URL+"/factory", "catalog-test-secret", true))
	out := httptest.NewRecorder()
	router.ServeHTTP(out, httptest.NewRequest(http.MethodGet, "/files/"+id, nil))
	if out.Code != http.StatusOK || out.Body.String() != "part,qty\nC0603,10\n" ||
		out.Header().Get("Content-Disposition") != `attachment; filename="bom.csv"` {
		t.Fatalf("unexpected attachment response: %d %s %s", out.Code, out.Header(), out.Body)
	}
}
