package handler

import (
	"crypto/subtle"
	"errors"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"inv-api-server/internal/repository"

	"github.com/gin-gonic/gin"
)

const factoryCatalogHeader = "X-Factory-Catalog-Token"

var factoryCode = regexp.MustCompile(`^[A-Z0-9][A-Z0-9._-]{0,49}$`)
var factoryFileID = regexp.MustCompile(`^[a-f0-9]{32}$`)

var factoryCatalogClient = &http.Client{
	Timeout: 15 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	},
}

func (h *ModelHandler) SyncFactoryModel(token string) gin.HandlerFunc {
	return func(c *gin.Context) {
		if token == "" || subtle.ConstantTimeCompare([]byte(c.GetHeader(factoryCatalogHeader)), []byte(token)) != 1 {
			c.JSON(http.StatusUnauthorized, gin.H{"error": "factory catalog authentication required"})
			return
		}
		var input repository.FactoryModel
		if c.ShouldBindJSON(&input) != nil || !factoryCode.MatchString(input.Code) ||
			(input.Kind != "inverter" && input.Kind != "battery") || input.Revision < 1 ||
			strings.TrimSpace(input.Name) == "" || utf8.RuneCountInString(input.Name) > 100 || strings.ContainsRune(input.Name, '\x00') {
			c.JSON(http.StatusBadRequest, gin.H{"error": "invalid factory model"})
			return
		}
		if err := h.modelService.SyncFactoryModel(c.Request.Context(), input); err != nil {
			if errors.Is(err, repository.ErrFactoryModelConflict) {
				c.JSON(http.StatusConflict, gin.H{"error": "factory model conflicts with registry"})
				return
			}
			c.JSON(http.StatusInternalServerError, gin.H{"error": "could not save factory model"})
			return
		}
		c.JSON(http.StatusOK, gin.H{"accepted": true, "code": input.Code})
	}
}

func FactoryCatalogRead(baseURL, token string, file bool) gin.HandlerFunc {
	base, parseError := url.Parse(strings.TrimRight(baseURL, "/"))
	return func(c *gin.Context) {
		if token == "" || parseError != nil || base.Host == "" || base.User != nil ||
			(base.Scheme != "http" && base.Scheme != "https") {
			c.JSON(http.StatusServiceUnavailable, gin.H{"error": "factory catalog is not configured"})
			return
		}
		target := base.JoinPath("api/catalog/bridge")
		if file {
			id := c.Param("fileId")
			if !factoryFileID.MatchString(id) {
				c.Status(http.StatusNotFound)
				return
			}
			target = base.JoinPath("api/catalog/bridge-file")
			target.RawQuery = url.Values{"id": {id}}.Encode()
		}
		req, err := http.NewRequestWithContext(c.Request.Context(), http.MethodGet, target.String(), nil)
		if err != nil {
			c.Status(http.StatusServiceUnavailable)
			return
		}
		req.Header.Set(factoryCatalogHeader, token)
		resp, err := factoryCatalogClient.Do(req)
		if err != nil {
			c.JSON(http.StatusBadGateway, gin.H{"error": "factory catalog unavailable"})
			return
		}
		defer resp.Body.Close()
		if file && resp.StatusCode == http.StatusNotFound {
			c.Status(http.StatusNotFound)
			return
		}
		const limit = 50 * 1024 * 1024
		if resp.StatusCode != http.StatusOK || resp.ContentLength < 0 || resp.ContentLength > limit {
			c.JSON(http.StatusBadGateway, gin.H{"error": "invalid factory catalog response"})
			return
		}
		c.Header("Cache-Control", "no-store")
		c.Header("X-Content-Type-Options", "nosniff")
		c.Header("Content-Security-Policy", "sandbox")
		extra := map[string]string{}
		if file {
			extra["Content-Disposition"] = resp.Header.Get("Content-Disposition")
		}
		c.DataFromReader(http.StatusOK, resp.ContentLength, resp.Header.Get("Content-Type"), io.LimitReader(resp.Body, limit), extra)
	}
}
