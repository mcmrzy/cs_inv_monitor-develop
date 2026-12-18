package otarelease

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"time"
)

var (
	ErrUnavailable = errors.New("固件签名服务不可用，未发布，请检查签名服务后重试")
	ErrInvalid     = errors.New("固件签名或安全版本无效，未发布")
)

// Sign contacts only the configured local socket; no proxy, redirects or
// request-selected network destinations. The caller verifies the signature.
func Sign(ctx context.Context, socket string, req Request) (string, error) {
	if !filepath.IsAbs(socket) {
		return "", ErrUnavailable
	}
	b, err := json.Marshal(req)
	if err != nil {
		return "", ErrInvalid
	}
	client := &http.Client{Timeout: 4 * time.Second, Transport: &http.Transport{
		DisableKeepAlives: true,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", socket)
		},
	}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	r, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://ota-signer"+SignPath, bytes.NewReader(b))
	if err != nil {
		return "", ErrUnavailable
	}
	r.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(r)
	if err != nil {
		return "", ErrUnavailable
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnprocessableEntity {
		return "", ErrImage
	}
	if resp.StatusCode != http.StatusOK {
		return "", ErrUnavailable
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 1025))
	var result Response
	if err != nil || len(data) > 1024 || json.Unmarshal(data, &result) != nil || len(result.Signature) != 88 {
		return "", ErrInvalid
	}
	return result.Signature, nil
}
