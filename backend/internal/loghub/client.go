package loghub

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Kind 是 OpsHub 客户端错误的分类，RPC 层据此保留可读的错误前缀。
type Kind string

const (
	KindInvalidConfig Kind = "invalid_config"
	KindAuth          Kind = "auth"
	KindForbidden     Kind = "forbidden"
	KindNotFound      Kind = "not_found"
	KindAPI           Kind = "api"
	KindNetwork       Kind = "network"
)

// APIError 携带 OpsHub 返回的状态码与错误描述。
type APIError struct {
	Kind    Kind
	Message string
	Status  int
}

func (e *APIError) Error() string { return e.Message }

func IsKind(err error, kind Kind) bool {
	var apiErr *APIError
	return errors.As(err, &apiErr) && apiErr.Kind == kind
}

func apiError(kind Kind, format string, args ...any) *APIError {
	return &APIError{Kind: kind, Message: fmt.Sprintf(format, args...)}
}

// Config 是连接 OpsHub 的全部参数。OpsHub 仅支持 OIDC 登录，
// 因此凭证只能来自浏览器登录后写入 localStorage 的 token。
type Config struct {
	BaseURL            string
	AccessToken        string
	RefreshToken       string
	Timeout            time.Duration
	InsecureSkipVerify bool
	// TokenStore 持久化刷新后的 token；为 nil 时只保存在内存。
	TokenStore *TokenStore
	// StoreKey 是 TokenStore 里的连接标识，通常是 DBX 连接 ID。
	StoreKey string
}

// Client 是带登录态缓存的 OpsHub 日志查询客户端，只发起读请求。
type Client struct {
	cfg      Config
	http     *http.Client
	base     string // 形如 https://opshub.example.com/api/v1/loghub
	authBase string // 形如 https://opshub.example.com/api/v1
	mu       sync.Mutex
	token    string
	refresh  string
	loginMu  sync.Mutex
	// configAccess / configRefresh 是 DBX 下发的原始凭证，用于判断用户是否重贴了 token。
	configAccess  string
	configRefresh string
}

const maxBodyBytes = 32 << 20

// NewClient 校验配置并创建客户端。BaseURL 可以带或不带 /api/v1/loghub 后缀。
func NewClient(cfg Config) (*Client, error) {
	base, authBase, err := normalizeBaseURL(cfg.BaseURL)
	if err != nil {
		return nil, err
	}
	cfg.AccessToken = strings.TrimSpace(cfg.AccessToken)
	cfg.RefreshToken = strings.TrimSpace(cfg.RefreshToken)
	if cfg.AccessToken == "" && cfg.RefreshToken == "" {
		return nil, apiError(KindInvalidConfig, "缺少 access_token：OpsHub 仅支持 OIDC 登录，请从浏览器 localStorage 的 opshub_access_token 复制令牌后填入连接")
	}
	if cfg.Timeout <= 0 {
		cfg.Timeout = 30 * time.Second
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.TLSClientConfig = &tls.Config{InsecureSkipVerify: cfg.InsecureSkipVerify} //nolint:gosec // 连接配置显式允许内网自签证书
	client := &Client{
		cfg:           cfg,
		base:          base,
		authBase:      authBase,
		http:          &http.Client{Transport: transport, Timeout: cfg.Timeout},
		configAccess:  cfg.AccessToken,
		configRefresh: cfg.RefreshToken,
	}
	// 配置里的凭证没变时，优先用上次刷新后落盘的值：OpsHub 的 refresh_token 轮换，
	// 旧的已作废，DBX 重新下发的还是那份旧的。
	if storedAccess, storedRefresh := cfg.TokenStore.Load(cfg.StoreKey, cfg.AccessToken, cfg.RefreshToken); storedAccess != "" {
		client.token = storedAccess
		client.refresh = storedRefresh
	}
	return client, nil
}

// normalizeBaseURL 统一接口前缀。线上前端实际使用 /api/v1/loghub/logs/*，
// 刷新与当前用户信息仍挂在 /api/v1/auth/* 下。
func normalizeBaseURL(raw string) (string, string, error) {
	base := strings.TrimRight(strings.TrimSpace(raw), "/")
	if base == "" {
		return "", "", apiError(KindInvalidConfig, "base_url is required")
	}
	parsed, err := url.Parse(base)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return "", "", apiError(KindInvalidConfig, "base_url must be an absolute http(s) URL")
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return "", "", apiError(KindInvalidConfig, "base_url must use http or https")
	}
	switch {
	case strings.HasSuffix(base, "/api/v1/loghub"):
		// 已经是完整日志接口前缀。
	case strings.HasSuffix(base, "/api/v1"):
		base += "/loghub"
	default:
		base += "/api/v1/loghub"
	}
	return base, strings.TrimSuffix(base, "/loghub"), nil
}

func (c *Client) BaseURL() string { return c.base }

// CloseIdleConnections 释放连接池；连接断开或重建时调用。
func (c *Client) CloseIdleConnections() { c.http.CloseIdleConnections() }

const tokenHelp = "请从浏览器 localStorage 重新复制 opshub_access_token / opshub_refresh_token 后更新连接"

// EnsureToken 按 access_token → 缓存 token → refresh_token 的顺序取凭证。
func (c *Client) EnsureToken(ctx context.Context) error {
	c.mu.Lock()
	cached := c.token
	refresh := c.refreshTokenLocked()
	c.mu.Unlock()
	if cached != "" || c.cfg.AccessToken != "" {
		return nil
	}

	c.loginMu.Lock()
	defer c.loginMu.Unlock()
	c.mu.Lock()
	cached = c.token
	refresh = c.refreshTokenLocked()
	c.mu.Unlock()
	if cached != "" || c.cfg.AccessToken != "" {
		return nil
	}
	if refresh != "" {
		return c.refreshAccessToken(ctx, refresh)
	}
	return apiError(KindAuth, "OpsHub access_token 不可用，且未配置 refresh_token："+tokenHelp)
}

func (c *Client) refreshTokenLocked() string {
	if c.refresh != "" {
		return c.refresh
	}
	return c.cfg.RefreshToken
}

// currentToken 优先使用刷新得到的新 token；静态 access_token 作为初始兜底。
func (c *Client) currentToken() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.token != "" {
		return c.token
	}
	return c.cfg.AccessToken
}

// recoverToken 在 401 后清空缓存并尝试用 refresh_token 换新 token。
func (c *Client) recoverToken(ctx context.Context) error {
	c.loginMu.Lock()
	defer c.loginMu.Unlock()
	c.mu.Lock()
	c.token = ""
	refresh := c.refreshTokenLocked()
	c.mu.Unlock()
	if refresh != "" {
		return c.refreshAccessToken(ctx, refresh)
	}
	return apiError(KindAuth, "OpsHub 认证已失效，且未配置 refresh_token："+tokenHelp)
}

func (c *Client) refreshAccessToken(ctx context.Context, refreshToken string) error {
	data, status, err := c.send(ctx, http.MethodPost, c.authBase+"/auth/refresh", map[string]string{
		"refresh_token": refreshToken,
	}, "")
	if err != nil {
		return err
	}
	if status < 200 || status >= 300 {
		return apiError(KindAuth, "OpsHub 刷新令牌失败（HTTP %d）：%s；%s", status, responseDetail(data), tokenHelp)
	}
	var payload authPayload
	if err := json.Unmarshal(data, &payload); err != nil {
		return apiError(KindAuth, "OpsHub 刷新令牌响应无法解析（HTTP %d）", status)
	}
	access := strings.TrimSpace(payload.AccessToken)
	if access == "" {
		return apiError(KindAuth, "OpsHub 刷新令牌失败：响应缺少 access_token；"+tokenHelp)
	}
	c.mu.Lock()
	c.token = access
	if next := strings.TrimSpace(payload.RefreshToken); next != "" {
		c.refresh = next
	}
	refresh := c.refresh
	c.mu.Unlock()
	// 轮换后的 token 必须落盘：否则 sidecar 重启后 DBX 会重新下发已作废的旧 refresh_token。
	c.cfg.TokenStore.Save(c.cfg.StoreKey, access, refresh, c.configAccess, c.configRefresh)
	return nil
}

type authPayload struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	Detail       any    `json:"detail"`
	Message      string `json:"message"`
}

// request 执行一次带认证的读请求；401 时用 refresh_token 换新 token 并重试一次。
func (c *Client) request(ctx context.Context, method, path string, query url.Values, body any, out any) error {
	target := c.base + path
	if len(query) > 0 {
		target += "?" + query.Encode()
	}
	return c.requestURL(ctx, method, target, body, out)
}

// requestURL 是 request 的绝对地址版本，供 /auth/me 这类非 /loghub 路径复用。
func (c *Client) requestURL(ctx context.Context, method, target string, body any, out any) error {
	if err := c.EnsureToken(ctx); err != nil {
		return err
	}
	data, status, err := c.send(ctx, method, target, body, c.currentToken())
	if err != nil {
		return err
	}
	if shouldRecover(status, data) {
		if recoverErr := c.recoverToken(ctx); recoverErr != nil {
			return recoverErr
		}
		data, status, err = c.send(ctx, method, target, body, c.currentToken())
		if err != nil {
			return err
		}
	}
	if status < 200 || status >= 300 {
		return errorFromResponse(status, data)
	}
	if out != nil {
		if err := json.Unmarshal(data, out); err != nil {
			return apiError(KindAPI, "OpsHub 响应无法解析：%v", err)
		}
	}
	return nil
}

// GetCurrentUser 验证 token 有效性并返回 OpsHub 当前用户（GET /api/v1/auth/me）。
func (c *Client) GetCurrentUser(ctx context.Context) (any, error) {
	var out any
	if err := c.requestURL(ctx, http.MethodGet, c.authBase+"/auth/me", nil, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// shouldRecover 判断响应是否代表 token 失效。日志接口用 401，
// /auth/me 在未认证时返回 403 + "Not authenticated"，也要触发刷新。
func shouldRecover(status int, data []byte) bool {
	if status == http.StatusUnauthorized {
		return true
	}
	if status != http.StatusForbidden {
		return false
	}
	detail := strings.ToLower(responseDetail(data))
	for _, marker := range []string{"not authenticated", "未登录", "未认证", "会话已失效"} {
		if strings.Contains(detail, marker) {
			return true
		}
	}
	return false
}

func (c *Client) send(ctx context.Context, method, target string, body any, token string) ([]byte, int, error) {
	var reader io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			return nil, 0, apiError(KindAPI, "请求体编码失败：%v", err)
		}
		reader = bytes.NewReader(encoded)
	}
	req, err := http.NewRequestWithContext(ctx, method, target, reader)
	if err != nil {
		return nil, 0, apiError(KindInvalidConfig, "请求地址无效：%v", err)
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, 0, apiError(KindNetwork, "无法连接 OpsHub：%v", err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBodyBytes))
	if err != nil {
		return nil, resp.StatusCode, apiError(KindNetwork, "读取 OpsHub 响应失败：%v", err)
	}
	return data, resp.StatusCode, nil
}

func errorFromResponse(status int, data []byte) error {
	detail := responseDetail(data)
	if detail == "" {
		detail = http.StatusText(status)
	}
	switch status {
	case http.StatusUnauthorized:
		return &APIError{Kind: KindAuth, Message: "OpsHub 认证失败：" + detail, Status: status}
	case http.StatusForbidden:
		return &APIError{Kind: KindForbidden, Message: "OpsHub 拒绝访问：" + detail, Status: status}
	case http.StatusNotFound:
		return &APIError{Kind: KindNotFound, Message: "OpsHub 资源不存在：" + detail, Status: status}
	default:
		return &APIError{Kind: KindAPI, Message: fmt.Sprintf("OpsHub 返回 HTTP %d：%s", status, detail), Status: status}
	}
}

// responseDetail 兼容 FastAPI 的字符串 detail 与校验错误数组。
func responseDetail(data []byte) string {
	var payload struct {
		Detail  any    `json:"detail"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal(data, &payload); err != nil {
		return truncate(strings.TrimSpace(string(data)), 500)
	}
	switch detail := payload.Detail.(type) {
	case string:
		if strings.TrimSpace(detail) != "" {
			return truncate(strings.TrimSpace(detail), 500)
		}
	case []any:
		if len(detail) > 0 {
			if encoded, err := json.Marshal(detail); err == nil {
				return truncate(string(encoded), 500)
			}
		}
	case map[string]any:
		if encoded, err := json.Marshal(detail); err == nil {
			return truncate(string(encoded), 500)
		}
	}
	if strings.TrimSpace(payload.Message) != "" {
		return truncate(strings.TrimSpace(payload.Message), 500)
	}
	return truncate(strings.TrimSpace(string(data)), 500)
}

func truncate(value string, limit int) string {
	if len(value) <= limit {
		return value
	}
	return value[:limit]
}

// ---------- 数据源 / 服务 / 字段 ----------

func (c *Client) ListDatasources(ctx context.Context) (any, error) {
	var out any
	if err := c.request(ctx, http.MethodGet, "/logs/datasources", nil, nil, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// ActiveDatasources 返回当前激活的数据源；日志查询固定 category=logs。
func (c *Client) ActiveDatasources(ctx context.Context, category string) (any, error) {
	query := url.Values{}
	if strings.TrimSpace(category) != "" {
		query.Set("category", strings.TrimSpace(category))
	}
	var out any
	if err := c.request(ctx, http.MethodGet, "/logs/datasources/active", query, nil, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// MetadataQuery 是服务与字段查询共用的筛选条件。
type MetadataQuery struct {
	Datasource string
	Service    string
	Keyword    string
	Start      int64
	End        int64
}

func (q MetadataQuery) values() url.Values {
	values := url.Values{}
	if q.Datasource != "" {
		values.Set("datasource", q.Datasource)
	}
	if q.Service != "" {
		values.Set("service", q.Service)
	}
	if q.Keyword != "" {
		values.Set("keyword", q.Keyword)
	}
	if q.Start > 0 {
		values.Set("start", strconv.FormatInt(q.Start, 10))
	}
	if q.End > 0 {
		values.Set("end", strconv.FormatInt(q.End, 10))
	}
	return values
}

func (c *Client) ListServices(ctx context.Context, query MetadataQuery) (any, error) {
	var out any
	if err := c.request(ctx, http.MethodGet, "/logs/services", query.values(), nil, &out); err != nil {
		return nil, err
	}
	return out, nil
}

func (c *Client) ListFields(ctx context.Context, query MetadataQuery) (any, error) {
	var out any
	if err := c.request(ctx, http.MethodGet, "/logs/fields", query.values(), nil, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// ---------- 日志查询 ----------

// TimeRange 与线上前端的请求体一致；不使用的字段序列化为 null，preset 不使用时省略。
type TimeRange struct {
	Relative *string `json:"relative"`
	Start    *int64  `json:"start"`
	End      *int64  `json:"end"`
	Preset   *string `json:"preset,omitempty"`
}

// SearchRequest 是 POST /logs/search 的请求体。
type SearchRequest struct {
	TimeRange  TimeRange `json:"time_range"`
	Service    *string   `json:"service"`
	QueryText  *string   `json:"query_text"`
	Filters    []any     `json:"filters"`
	Limit      int       `json:"limit"`
	Sort       Sort      `json:"sort"`
	Datasource *string   `json:"datasource"`
}

type Sort struct {
	Field     string `json:"field"`
	Direction string `json:"direction"`
}

// SearchResponse 保留服务端原始 items，并透传 total / has_more / next_cursor。
type SearchResponse struct {
	Items      []any  `json:"items"`
	Total      *int64 `json:"total"`
	HasMore    bool   `json:"has_more"`
	NextCursor any    `json:"next_cursor"`
}

func (c *Client) SearchLogs(ctx context.Context, body SearchRequest) (SearchResponse, error) {
	var out SearchResponse
	if err := c.request(ctx, http.MethodPost, "/logs/search", nil, body, &out); err != nil {
		return SearchResponse{}, err
	}
	if out.Items == nil {
		out.Items = []any{}
	}
	return out, nil
}

// ContextRequest 是 POST /logs/context 的请求体。
type ContextRequest struct {
	Timestamp  int64          `json:"timestamp"`
	Labels     map[string]any `json:"labels"`
	Stream     string         `json:"stream"`
	Before     int            `json:"before"`
	After      int            `json:"after"`
	Datasource *string        `json:"datasource"`
}

func (c *Client) LogContext(ctx context.Context, body ContextRequest) (any, error) {
	var out any
	if err := c.request(ctx, http.MethodPost, "/logs/context", nil, body, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// ---------- 链路追踪 ----------

// TraceSearchQuery 是 GET /traces 的查询参数。
type TraceSearchQuery struct {
	Datasource  string
	Service     string
	Operation   string
	MinDuration string
	Relative    *string
	Start       *int64
	End         *int64
	Limit       int
}

func (q TraceSearchQuery) values() url.Values {
	values := url.Values{}
	if q.Datasource != "" {
		values.Set("datasource", q.Datasource)
	}
	if q.Service != "" {
		values.Set("service", q.Service)
	}
	if q.Operation != "" {
		values.Set("operation", q.Operation)
	}
	if q.MinDuration != "" {
		values.Set("min_duration", q.MinDuration)
	}
	if q.Relative != nil {
		values.Set("relative", *q.Relative)
	}
	if q.Start != nil {
		values.Set("start", strconv.FormatInt(*q.Start, 10))
	}
	if q.End != nil {
		values.Set("end", strconv.FormatInt(*q.End, 10))
	}
	if q.Limit > 0 {
		values.Set("limit", strconv.Itoa(q.Limit))
	}
	return values
}

// TraceSummary 是 traces 搜索结果中的单条摘要。
type TraceSummary struct {
	TraceID       string `json:"trace_id"`
	RootService   string `json:"root_service"`
	RootOperation string `json:"root_operation"`
	StartTimeMS   int64  `json:"start_time_ms"`
	DurationMS    int64  `json:"duration_ms"`
	ServiceCount  int    `json:"service_count"`
	SpanCount     int    `json:"span_count"`
	HasError      bool   `json:"has_error"`
}

// TraceSearchResult 保留 traces 列表、总量与错误信息。
type TraceSearchResult struct {
	Traces []TraceSummary `json:"traces"`
	Total  int            `json:"total"`
	Limit  int            `json:"limit"`
	Error  any            `json:"error"`
}

func (c *Client) SearchTraces(ctx context.Context, query TraceSearchQuery) (TraceSearchResult, error) {
	var out TraceSearchResult
	if err := c.request(ctx, http.MethodGet, "/traces", query.values(), nil, &out); err != nil {
		return TraceSearchResult{}, err
	}
	if out.Traces == nil {
		out.Traces = []TraceSummary{}
	}
	return out, nil
}

// TraceServicesQuery 是 GET /traces/services 的查询参数。
type TraceServicesQuery struct {
	Datasource string
	Relative   *string
	Start      *int64
	End        *int64
}

func (q TraceServicesQuery) values() url.Values {
	values := url.Values{}
	if q.Datasource != "" {
		values.Set("datasource", q.Datasource)
	}
	if q.Relative != nil {
		values.Set("relative", *q.Relative)
	}
	if q.Start != nil {
		values.Set("start", strconv.FormatInt(*q.Start, 10))
	}
	if q.End != nil {
		values.Set("end", strconv.FormatInt(*q.End, 10))
	}
	return values
}

// TraceServicesResult 是 traces 数据源下的服务列表。
type TraceServicesResult struct {
	Services []string `json:"services"`
	Error    any      `json:"error"`
}

func (c *Client) ListTraceServices(ctx context.Context, query TraceServicesQuery) (TraceServicesResult, error) {
	var out TraceServicesResult
	if err := c.request(ctx, http.MethodGet, "/traces/services", query.values(), nil, &out); err != nil {
		return TraceServicesResult{}, err
	}
	if out.Services == nil {
		out.Services = []string{}
	}
	return out, nil
}

// TraceSpanStatus 是 span 的状态码与描述；code 为任意值以兼容后端类型变化。
type TraceSpanStatus struct {
	Code    any    `json:"code"`
	Message string `json:"message"`
}

// TraceSpan 是 trace 详情中的单个 span，tags 保持原始键值。
type TraceSpan struct {
	SpanID       string          `json:"span_id"`
	ParentSpanID string          `json:"parent_span_id"`
	TraceID      string          `json:"trace_id"`
	Operation    string          `json:"operation"`
	Service      string          `json:"service"`
	Kind         string          `json:"kind"`
	StartTimeMS  int64           `json:"start_time_ms"`
	DurationMS   int64           `json:"duration_ms"`
	Status       TraceSpanStatus `json:"status"`
	Tags         map[string]any  `json:"tags"`
	ServiceTags  map[string]any  `json:"service_tags"`
}

// TraceDetail 是 GET /traces/{traceId} 的响应。
type TraceDetail struct {
	TraceID      string      `json:"trace_id"`
	StartTimeMS  int64       `json:"start_time_ms"`
	DurationMS   int64       `json:"duration_ms"`
	SpanCount    int         `json:"span_count"`
	ServiceCount int         `json:"service_count"`
	HasError     bool        `json:"has_error"`
	Services     []any       `json:"services"`
	Spans        []TraceSpan `json:"spans"`
}

func (c *Client) GetTrace(ctx context.Context, traceID, datasource string) (TraceDetail, error) {
	query := url.Values{"datasource": {datasource}}
	var out TraceDetail
	if err := c.request(ctx, http.MethodGet, "/traces/"+url.PathEscape(traceID), query, nil, &out); err != nil {
		return TraceDetail{}, err
	}
	if out.Spans == nil {
		out.Spans = []TraceSpan{}
	}
	if out.Services == nil {
		out.Services = []any{}
	}
	return out, nil
}

// TraceLogsRequest 是 POST /traces/{traceId}/logs 的请求体。
type TraceLogsRequest struct {
	TraceDatasource string  `json:"trace_datasource"`
	LogsDatasource  *string `json:"logs_datasource"`
	Limit           int     `json:"limit"`
}

// TraceLogsResult 返回 trace 关联日志；error 可能是 Tempo 未配置日志源等提示。
type TraceLogsResult struct {
	TraceID string `json:"trace_id"`
	Logs    []any  `json:"logs"`
	Error   any    `json:"error"`
}

func (c *Client) GetTraceLogs(ctx context.Context, traceID string, body TraceLogsRequest) (TraceLogsResult, error) {
	var out TraceLogsResult
	path := "/traces/" + url.PathEscape(traceID) + "/logs"
	if err := c.request(ctx, http.MethodPost, path, nil, body, &out); err != nil {
		return TraceLogsResult{}, err
	}
	if out.Logs == nil {
		out.Logs = []any{}
	}
	return out, nil
}
