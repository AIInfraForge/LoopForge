// Package feishu reads a caller-selected document using a single Feishu app.
// It owns no credentials, login state, or caches. All data stays with the caller.
package feishu

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

const (
	apiBase  = "https://open.feishu.cn/open-apis/"
	maxJSON  = 4 << 20
	maxMedia = 20 << 20
)

type Client struct {
	http *http.Client
}

func NewClient() *Client {
	return &Client{http: &http.Client{
		Transport: &http.Transport{
			DialContext:            (&net.Dialer{Timeout: 5 * time.Second}).DialContext,
			TLSHandshakeTimeout:    5 * time.Second,
			MaxResponseHeaderBytes: 64 << 10,
			IdleConnTimeout:        60 * time.Second,
			ForceAttemptHTTP2:      true,
		},
		Timeout:       15 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

// Error messages must never contain URLs, credentials, upstream messages or bodies.
type failure string

func (f failure) Error() string { return string(f) }

const (
	badLink         failure = "请使用飞书新版云文档、知识库或电子表格的 HTTPS 链接。"
	badCredentials  failure = "飞书应用认证失败，请检查 App ID、App Secret 和应用状态。"
	expired         failure = "飞书应用访问令牌已失效，请重试。"
	denied          failure = "飞书应用无权访问，请检查应用权限和目标资源的阅读权限。"
	missing         failure = "未找到目标资源，或飞书应用没有访问权限。"
	throttled       failure = "飞书请求过于频繁，请稍后重试。"
	unsupported     failure = "暂不支持该类型的飞书内容。"
	invalidResponse failure = "飞书返回的数据不完整或格式不支持。"
	tooLarge        failure = "飞书内容超出本次读取大小限制。"
	unavailable     failure = "飞书服务暂时不可用，请稍后重试。"
	exportDenied    failure = "飞书未允许导出，未下载该素材。"
	exportUnknown   failure = "无法确认飞书导出权限，未下载该素材。"
)

// PublicError converts errors from this package to safe user-facing text.
func PublicError(err error) string {
	var f failure
	switch {
	case err == nil:
		return ""
	case errors.Is(err, context.DeadlineExceeded):
		return "读取飞书内容超时，请稍后重试。"
	case errors.Is(err, context.Canceled):
		return "已取消飞书请求。"
	case errors.As(err, &f):
		return f.Error()
	default:
		return unavailable.Error()
	}
}

// IsTokenExpired allows the caller to renew only its original app token.
func IsTokenExpired(err error) bool { return errors.Is(err, expired) }

var (
	resourceID = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,128}$`)
	domain     = regexp.MustCompile(`^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)?feishu\.cn$`)
	docPath    = regexp.MustCompile(`^/(docx|wiki|sheets)/([A-Za-z0-9_-]{1,128})/?$`)
)

type link struct{ kind, id, sheet, area string }

// ValidateURL accepts resource references only. Never dereference the user URL.
func ValidateURL(raw string) error {
	_, err := parseLink(raw)
	return err
}

func parseLink(raw string) (link, error) {
	if len(raw) > 2048 {
		return link{}, badLink
	}
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Scheme != "https" || u.User != nil || !domain.MatchString(strings.ToLower(u.Host)) || u.RawPath != "" || (u.Fragment != "" && !resourceID.MatchString(u.Fragment)) {
		return link{}, badLink
	}
	path := docPath.FindStringSubmatch(u.Path)
	q, err := url.ParseQuery(u.RawQuery)
	if err != nil || path == nil {
		return link{}, badLink
	}
	ref := link{kind: path[1], id: path[2], sheet: q.Get("sheet"), area: q.Get("range")}
	for key, values := range q {
		if len(values) != 1 {
			return link{}, badLink
		}
		switch key {
		case "from", "source", "fromScene", "share_token", "sheet":
			if !resourceID.MatchString(values[0]) {
				return link{}, badLink
			}
		case "range":
			if _, ok := parseRange(ref.area); !ok || ref.sheet == "" {
				return link{}, badLink
			}
		default:
			return link{}, badLink
		}
	}
	if ref.kind == "docx" && ref.sheet != "" {
		return link{}, badLink
	}
	return ref, nil
}

type envelope struct {
	Code  *int            `json:"code"`
	Data  json.RawMessage `json:"data"`
	Token string          `json:"tenant_access_token"`
}

func apiError(code int) error {
	switch code {
	case 0:
		return nil
	case 99991663, 99991661:
		return expired
	case 99991400:
		return throttled
	case 131006, 1770032, 99991672, 99991676, 99991679:
		return denied
	case 131005, 131012:
		return missing
	default:
		return unavailable
	}
}

// request is the only outbound transport. Call sites supply fixed API templates
// and validated identifiers. All POSTs except app authentication are read tools.
func (c *Client) request(ctx context.Context, token, path string, body any, limit int64) ([]byte, string, error) {
	var input io.Reader
	method := http.MethodGet
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, "", invalidResponse
		}
		input, method = bytes.NewReader(b), http.MethodPost
	}
	req, err := http.NewRequestWithContext(ctx, method, apiBase+path, input)
	if err != nil {
		return nil, "", badLink
	}
	if input != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, "", ctx.Err()
		}
		if errors.Is(err, context.DeadlineExceeded) {
			return nil, "", context.DeadlineExceeded
		}
		return nil, "", unavailable
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusUnauthorized:
		return nil, "", expired
	case http.StatusForbidden:
		return nil, "", denied
	case http.StatusNotFound:
		return nil, "", missing
	case http.StatusTooManyRequests:
		return nil, "", throttled
	default:
		if resp.StatusCode == http.StatusBadRequest {
			var e envelope
			if json.NewDecoder(io.LimitReader(resp.Body, 16<<10)).Decode(&e) == nil && e.Code != nil && *e.Code != 0 {
				return nil, "", apiError(*e.Code)
			}
		}
		return nil, "", unavailable
	}
	if resp.ContentLength > limit {
		return nil, "", tooLarge
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		if ctx.Err() != nil {
			return nil, "", ctx.Err()
		}
		return nil, "", unavailable
	}
	if int64(len(data)) > limit {
		return nil, "", tooLarge
	}
	return data, resp.Header.Get("Content-Type"), nil
}

func (c *Client) api(ctx context.Context, token, path string, body, out any) error {
	if token == "" {
		return expired
	}
	raw, _, err := c.request(ctx, token, path, body, maxJSON)
	if err != nil {
		return err
	}
	var e envelope
	if json.Unmarshal(raw, &e) != nil || e.Code == nil {
		return invalidResponse
	}
	if err := apiError(*e.Code); err != nil {
		return err
	}
	if bytes.Equal(e.Data, []byte("null")) || json.Unmarshal(e.Data, out) != nil {
		return invalidResponse
	}
	return nil
}

// Authenticate checks only app credentials, never resource access.
func (c *Client) Authenticate(ctx context.Context, appID, secret string) (string, error) {
	if !strings.HasPrefix(appID, "cli_") || !resourceID.MatchString(strings.TrimPrefix(appID, "cli_")) || strings.TrimSpace(secret) == "" || len(secret) > 4096 {
		return "", badCredentials
	}
	raw, _, err := c.request(ctx, "", "auth/v3/tenant_access_token/internal", map[string]string{"app_id": appID, "app_secret": secret}, 64<<10)
	if err != nil {
		if err == denied || err == expired {
			return "", badCredentials
		}
		return "", err
	}
	var e envelope
	if json.Unmarshal(raw, &e) != nil || e.Code == nil {
		return "", invalidResponse
	}
	if *e.Code == 99991400 {
		return "", throttled
	}
	if *e.Code != 0 || strings.TrimSpace(e.Token) == "" || strings.ContainsAny(e.Token, " \t\r\n") {
		return "", badCredentials
	}
	return e.Token, nil
}

func (c *Client) checkExport(ctx context.Context, token, mediaToken string) error {
	if !resourceID.MatchString(mediaToken) {
		return exportUnknown
	}
	var data struct {
		Allowed *bool `json:"auth_result"`
	}
	err := c.api(ctx, token, "drive/v1/permissions/"+mediaToken+"/members/auth?type=file&action=export", nil, &data)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err == expired || err == throttled {
		return err
	}
	if err != nil || data.Allowed == nil {
		return exportUnknown
	}
	if !*data.Allowed {
		return exportDenied
	}
	return nil
}

// Download accepts only a media token from a freshly verified parent document.
// The caller must check that parent and the active binding before delivery.
func (c *Client) Download(ctx context.Context, token, mediaToken string) ([]byte, string, error) {
	ctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	if err := c.checkExport(ctx, token, mediaToken); err != nil {
		return nil, "", err
	}
	data, header, err := c.request(ctx, token, "drive/v1/medias/"+mediaToken+"/download", nil, maxMedia)
	if err != nil {
		return nil, "", err
	}
	if len(data) == 0 {
		return nil, "", invalidResponse
	}
	typ, _, _ := mime.ParseMediaType(header)
	// Downloads also use HTTP 200 for some JSON business errors. Never
	// deliver those messages as attachments, even if the MIME header is off.
	if b := bytes.TrimSpace(data); len(b) > 0 && b[0] == '{' {
		var e envelope
		if json.Unmarshal(b, &e) == nil && e.Code != nil && *e.Code != 0 {
			return nil, "", apiError(*e.Code)
		}
	}
	if typ == "" {
		typ = http.DetectContentType(data)
	}
	return data, typ, nil
}
