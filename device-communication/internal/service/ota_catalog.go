package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"
)

var catalogSN = regexp.MustCompile(`^[A-Z0-9]{16}$`)
var catalogRequestID = regexp.MustCompile(`^[0-9a-f]{16}$`)

type CatalogQuery struct {
	V         int             `json:"v"`
	Type      string          `json:"type"`
	SN        string          `json:"sn"`
	RequestID string          `json:"request_id"`
	Epoch     uint32          `json:"epoch"`
	Index     uint32          `json:"index"`
	Target    string          `json:"target"`
	Raw       json.RawMessage `json:"-"`
	queuedAt  time.Time
}
type PanelRPCPublisher interface {
	PublishPanelRPC(context.Context, string, []byte) error
}
type FirmwareCatalogService struct {
	apiServer, key string
	publisher      PanelRPCPublisher
	client         *http.Client
	queue          chan CatalogQuery
	once           sync.Once
}

func NewFirmwareCatalogService(apiServer, key string, publisher PanelRPCPublisher) *FirmwareCatalogService {
	return &FirmwareCatalogService{apiServer: strings.TrimRight(apiServer, "/"), key: key, publisher: publisher,
		client: &http.Client{Timeout: 5 * time.Second}, queue: make(chan CatalogQuery, 16)}
}
func NewPanelRPCService(apiServer, key string, publisher PanelRPCPublisher) *FirmwareCatalogService {
	return NewFirmwareCatalogService(apiServer, key, publisher)
}
func ParseCatalogQuery(topicSN string, payload []byte) (CatalogQuery, error) {
	q, err := parsePanelQuery(topicSN, payload)
	if err != nil || q.Type != "catalog.query" {
		return CatalogQuery{}, errors.New("invalid catalog query")
	}
	return q, nil
}
func parsePanelQuery(topicSN string, payload []byte) (CatalogQuery, error) {
	var e struct {
		V    int             `json:"v"`
		Data json.RawMessage `json:"data"`
	}
	if len(payload) > 512 || json.Unmarshal(payload, &e) != nil {
		return CatalogQuery{}, errors.New("invalid catalog query")
	}
	var q CatalogQuery
	if json.Unmarshal(e.Data, &q) != nil || e.V != 1 || q.V != 1 || q.SN != topicSN || !catalogSN.MatchString(q.SN) ||
		!catalogRequestID.MatchString(q.RequestID) {
		return CatalogQuery{}, errors.New("invalid panel query")
	}
	if q.Type == "catalog.query" {
		if q.Target != "esp" || q.Index >= 1000 {
			return CatalogQuery{}, errors.New("invalid catalog query")
		}
	} else if q.Type != "weather.query" {
		return CatalogQuery{}, errors.New("unsupported panel query")
	}
	q.Raw = append(json.RawMessage(nil), e.Data...)
	q.queuedAt = time.Now()
	return q, nil
}
func (s *FirmwareCatalogService) Enqueue(sn string, payload []byte) bool {
	q, err := parsePanelQuery(sn, payload)
	if err != nil {
		return false
	}
	select {
	case s.queue <- q:
		return true
	default:
		return false
	}
}
func (s *FirmwareCatalogService) Start(ctx context.Context) {
	s.once.Do(func() {
		go func() {
			for {
				select {
				case <-ctx.Done():
					return
				case q := <-s.queue:
					job, cancel := context.WithTimeout(ctx, 6*time.Second)
					_ = s.respond(job, q)
					cancel()
				}
			}
		}()
	})
}
func catalogFailure(q CatalogQuery) []byte {
	payload, _ := json.Marshal(map[string]interface{}{"v": 1, "action": panelAction(q), "sn": q.SN, "request_id": q.RequestID, "epoch": q.Epoch, "index": q.Index, "total": 0, "status": "error"})
	return payload
}
func (s *FirmwareCatalogService) respond(ctx context.Context, q CatalogQuery) error {
	payload, err := s.fetch(ctx, q)
	if err != nil {
		payload = catalogFailure(q)
	}
	// The catalog is local-device initiated; this publishes metadata only.
	// Confirmation and installation remain owned by the physical LCD task.
	return s.publisher.PublishPanelRPC(ctx, q.SN, payload)
}
func panelAction(q CatalogQuery) string {
	if q.Type == "weather.query" {
		return "weather"
	}
	return "catalog"
}
func (s *FirmwareCatalogService) fetch(ctx context.Context, q CatalogQuery) ([]byte, error) {
	if !q.queuedAt.IsZero() && time.Since(q.queuedAt) > 10*time.Second {
		return nil, errors.New("panel query expired in queue")
	}
	body, _ := json.Marshal(q)
	if len(q.Raw) > 0 {
		body = q.Raw
	}
	path := "/api/v1/internal/ota-catalog"
	if q.Type == "weather.query" {
		path = "/api/v1/internal/panel-weather"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.apiServer+path, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Internal-Key", s.key)
	resp, err := s.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4097))
	if err != nil || len(raw) > 4096 || resp.StatusCode != http.StatusOK {
		return nil, errors.New("catalog backend unavailable")
	}
	var envelope struct {
		Code int             `json:"code"`
		Data json.RawMessage `json:"data"`
	}
	if json.Unmarshal(raw, &envelope) != nil || envelope.Code != 0 || len(envelope.Data) > 1800 || len(envelope.Data) == 0 {
		return nil, errors.New("invalid catalog response")
	}
	var reply struct {
		V      int    `json:"v"`
		Action string `json:"action"`
		SN     string `json:"sn"`
		ID     string `json:"request_id"`
		Epoch  uint32 `json:"epoch"`
		Index  uint32 `json:"index"`
	}
	if json.Unmarshal(envelope.Data, &reply) != nil || reply.V != 1 || reply.Action != panelAction(q) || reply.SN != q.SN || reply.ID != q.RequestID || reply.Epoch != q.Epoch || (panelAction(q) == "catalog" && reply.Index != q.Index) {
		return nil, errors.New("uncorrelated panel response")
	}
	return envelope.Data, nil
}
