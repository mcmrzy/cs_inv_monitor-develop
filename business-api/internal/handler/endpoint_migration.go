package handler

import (
	"bytes"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"

	"inv-api-server/internal/middleware"
	"inv-api-server/internal/model"
	"inv-api-server/internal/repository"
	"inv-api-server/internal/service"
	"inv-api-server/pkg/response"
)

type EndpointMigrationHandler struct {
	repo                   *repository.EndpointMigrationRepository
	key                    ed25519.PrivateKey
	deviceURL, internalKey string
	client                 *http.Client
}

func NewEndpointMigrationHandler(repo *repository.EndpointMigrationRepository, seed, deviceURL, internalKey string) *EndpointMigrationHandler {
	return &EndpointMigrationHandler{
		repo: repo, key: service.EndpointMigrationKey(seed),
		deviceURL: strings.TrimRight(deviceURL, "/"), internalKey: internalKey,
		client: &http.Client{Timeout: 4 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
	}
}

func (h *EndpointMigrationHandler) RegisterPublic(api *gin.RouterGroup) {
	api.GET("/config/endpoints/v1/app", h.public("app"))
	api.GET("/config/endpoints/v1/panel/:sn", h.public("panel"))
}

func (h *EndpointMigrationHandler) RegisterAdmin(api gin.IRoutes) {
	systemAdmin := func(c *gin.Context) {
		if !middleware.GetIsSystemAdmin(c) {
			c.Abort()
			response.Error(c, 403, "system administrator required")
			return
		}
		c.Next()
	}
	api.GET("/endpoint-migrations", systemAdmin, h.list)
	api.POST("/endpoint-migrations", systemAdmin, h.create)
	api.POST("/endpoint-migrations/:revision/pause", systemAdmin, h.pause)
	api.POST("/endpoint-migrations/:revision/send/:sn", systemAdmin, h.send)
}

func (h *EndpointMigrationHandler) public(scope string) gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Header("Cache-Control", "no-store")
		sn := c.Param("sn")
		if len(h.key) == 0 || (scope == "panel" && !service.ValidEndpointSN(sn)) {
			response.Error(c, 404, "endpoint configuration unavailable")
			return
		}
		row, err := h.repo.Latest(c.Request.Context(), scope, sn)
		if err != nil || row.PausedAt != nil ||
			(scope == "app" && !service.EndpointAppEligible(row.AppPercent, c.GetHeader("X-Endpoint-Cohort"))) {
			response.Error(c, 404, "endpoint configuration unavailable")
			return
		}
		envelope, err := service.SignEndpointMigration(h.key, row, sn)
		if err != nil {
			response.Error(c, 503, "endpoint configuration unavailable")
			return
		}
		response.Success(c, envelope)
	}
}

func (h *EndpointMigrationHandler) list(c *gin.Context) {
	rows, err := h.repo.List(c.Request.Context())
	if err != nil {
		response.Error(c, 500, "cannot list endpoint migrations")
		return
	}
	response.Success(c, rows)
}

func (h *EndpointMigrationHandler) create(c *gin.Context) {
	if len(h.key) == 0 {
		response.Error(c, 503, "endpoint signing disabled")
		return
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 8192)
	var input model.EndpointMigrationInput
	if c.ShouldBindJSON(&input) != nil {
		response.Error(c, 400, "invalid endpoint migration")
		return
	}
	if err := service.ValidateEndpointMigration(input); err != nil {
		response.Error(c, 400, err.Error())
		return
	}
	row, err := h.repo.Create(c.Request.Context(), input, middleware.GetUserID(c))
	if errors.Is(err, repository.ErrEndpointMigrationTargets) {
		response.Error(c, 400, err.Error())
		return
	}
	if err != nil {
		response.Error(c, 500, "cannot create endpoint migration")
		return
	}
	response.Success(c, row)
}

func (h *EndpointMigrationHandler) pause(c *gin.Context) {
	revision, err := strconv.ParseInt(c.Param("revision"), 10, 32)
	if err != nil || revision < 1 {
		response.Error(c, 400, "invalid revision")
		return
	}
	row, err := h.repo.Pause(c.Request.Context(), int32(revision), middleware.GetUserID(c))
	if errors.Is(err, pgx.ErrNoRows) {
		response.Error(c, 404, "unknown revision")
		return
	}
	if err != nil {
		response.Error(c, 500, "cannot pause endpoint migration")
		return
	}
	response.Success(c, row)
}

func (h *EndpointMigrationHandler) send(c *gin.Context) {
	if len(h.key) == 0 || h.deviceURL == "" || h.internalKey == "" {
		response.Error(c, 503, "endpoint dispatch unavailable")
		return
	}
	sn := c.Param("sn")
	revision, err := strconv.ParseInt(c.Param("revision"), 10, 32)
	if err != nil || revision < 1 || !service.ValidEndpointSN(sn) {
		response.Error(c, 400, "invalid device or revision")
		return
	}
	row, err := h.repo.Latest(c.Request.Context(), "panel", sn)
	if err != nil || int64(row.Revision) != revision || row.PausedAt != nil {
		response.Error(c, 404, "no active revision for this device")
		return
	}
	envelope, err := service.SignEndpointMigration(h.key, row, sn)
	if err != nil {
		response.Error(c, 503, "cannot sign endpoint configuration")
		return
	}
	raw, err := json.Marshal(envelope)
	if err != nil {
		response.Error(c, 500, "cannot encode endpoint configuration")
		return
	}
	req, err := http.NewRequestWithContext(c.Request.Context(), http.MethodPost,
		h.deviceURL+"/api/v1/device/"+sn+"/endpoint-migration", bytes.NewReader(raw))
	if err != nil {
		response.Error(c, 503, "invalid device service address")
		return
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Internal-Key", h.internalKey)
	res, err := h.client.Do(req)
	if err != nil {
		response.Error(c, 502, "device service unavailable")
		return
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		response.Error(c, 502, "MQTT dispatch did not succeed")
		return
	}
	response.Success(c, gin.H{"revision": revision, "status": "sent"})
}
