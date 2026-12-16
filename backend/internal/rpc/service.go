package rpc

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jianfeigan/dbx-plugin-loghub/internal/loghub"
)

const pluginID = "io.github.jianfeigan.loghub"

// Error 是 RPC 层的统一错误。
type Error struct {
	Code    int
	Kind    string
	Message string
}

func (e *Error) Error() string { return e.Message }

// Request 合并 DBX 生命周期请求与插件方法参数。
type Request struct {
	ConnectionID string `json:"connectionId"`
	Connection   struct {
		ID                string         `json:"id"`
		Name              string         `json:"name"`
		Host              string         `json:"host"`
		Port              int            `json:"port"`
		AccessToken       string         `json:"access_token"`
		RefreshToken      string         `json:"refresh_token"`
		ExternalConfig    map[string]any `json:"external_config"`
		Secrets           map[string]any `json:"secrets"`
		ConnectionSecrets map[string]any `json:"connection_secrets"`
	} `json:"connection"`
	Runtime struct {
		Host string `json:"host"`
		Port int    `json:"port"`
	} `json:"runtime"`
	Secrets map[string]any `json:"secrets"`

	Datasource    string         `json:"datasource"`
	Category      string         `json:"category"`
	Keyword       string         `json:"keyword"`
	Relative      string         `json:"relative"`
	StartTime     any            `json:"startTime"`
	EndTime       any            `json:"endTime"`
	Service       string         `json:"service"`
	QueryText     string         `json:"queryText"`
	Limit         int            `json:"limit"`
	SortDirection string         `json:"sortDirection"`
	Timestamp     any            `json:"timestamp"`
	Labels        map[string]any `json:"labels"`
	Stream        string         `json:"stream"`
	Before        int            `json:"before"`
	After         int            `json:"after"`

	TraceID         string `json:"traceId"`
	TraceDatasource string `json:"traceDatasource"`
	LogsDatasource  string `json:"logsDatasource"`
	Operation       string `json:"operation"`
	MinDuration     string `json:"minDuration"`

	Tool      string          `json:"tool"`
	Arguments json.RawMessage `json:"arguments"`
	Lifecycle json.RawMessage `json:"lifecycle"`
}

// Service 管理每个 DBX 连接对应的 OpsHub 客户端。
type Service struct {
	mu        sync.Mutex
	sessions  map[string]*loghub.Client
	storeOnce sync.Once
	store     *loghub.TokenStore
}

func NewService() *Service {
	return &Service{sessions: map[string]*loghub.Client{}}
}

// tokenStore 懒加载 token 落盘仓库；数据目录不可用时退化为纯内存。
func (s *Service) tokenStore() *loghub.TokenStore {
	s.storeOnce.Do(func() {
		if dir := dataDir(); dir != "" {
			s.store = loghub.NewFileTokenStore(filepath.Join(dir, "token.json"))
		}
	})
	return s.store
}

func dataDir() string {
	return strings.TrimSpace(os.Getenv("DBX_PLUGIN_DATA_DIR"))
}

func (s *Service) Handle(ctx context.Context, method string, raw json.RawMessage) (any, *Error) {
	var request Request
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &request); err != nil {
			return nil, invalidParams("invalid request parameters")
		}
	}
	if strings.TrimSpace(request.ConnectionID) == "" {
		request.ConnectionID = strings.TrimSpace(request.Connection.ID)
	}

	switch method {
	case "mcp/tools":
		return mcpToolsResult(), nil
	case "mcp/call":
		return s.mcpCall(ctx, request)
	case "connection/test":
		return s.testConnection(ctx, request)
	case "connection/connect":
		return s.connect(ctx, request)
	case "connection/disconnect":
		return s.disconnect(request)
	case "loghub/ping":
		return map[string]any{"ok": true, "plugin": pluginID, "language": "go", "connectionId": request.ConnectionID}, nil
	case "loghub/datasources":
		return s.datasources(ctx, request)
	case "loghub/activeDatasource":
		return s.activeDatasource(ctx, request)
	case "loghub/services":
		return s.services(ctx, request)
	case "loghub/fields":
		return s.fields(ctx, request)
	case "loghub/search":
		return s.search(ctx, request)
	case "loghub/context":
		return s.logContext(ctx, request)
	case "loghub/traceServices":
		return s.traceServices(ctx, request)
	case "loghub/traces":
		return s.traces(ctx, request)
	case "loghub/trace":
		return s.trace(ctx, request)
	case "loghub/traceLogs":
		return s.traceLogs(ctx, request)
	default:
		return nil, &Error{Code: -32601, Kind: "method_not_found", Message: "method_not_found: " + method}
	}
}

func (s *Service) testConnection(ctx context.Context, request Request) (any, *Error) {
	client, buildErr := s.buildClient(request)
	if buildErr != nil {
		return nil, buildErr
	}
	defer client.CloseIdleConnections()
	user, userErr := client.GetCurrentUser(ctx)
	if userErr != nil {
		return nil, mapError(userErr)
	}
	return map[string]any{
		"success": true,
		"message": "已连接 OpsHub 日志查询",
		"baseURL": client.BaseURL(),
		"user":    user,
	}, nil
}

func (s *Service) connect(ctx context.Context, request Request) (any, *Error) {
	connectionID := strings.TrimSpace(request.ConnectionID)
	if connectionID == "" {
		if onlyID, _ := s.onlySession(); onlyID != "" {
			connectionID = onlyID
		} else {
			return nil, invalidParams("missing connection id; reopen the connection from DBX")
		}
	}
	client, err := s.resolveClient(connectionID, request)
	if err != nil {
		return nil, err
	}
	if tokenErr := client.EnsureToken(ctx); tokenErr != nil {
		return nil, mapError(tokenErr)
	}
	return map[string]any{
		"success":      true,
		"connectionId": connectionID,
		"message":      "已连接 OpsHub 日志查询",
		"baseURL":      client.BaseURL(),
	}, nil
}

func (s *Service) resolveClient(connectionID string, request Request) (*loghub.Client, *Error) {
	baseURL, _ := resolveEndpoint(request)
	if baseURL == "" {
		s.mu.Lock()
		existing := s.sessions[connectionID]
		s.mu.Unlock()
		if existing == nil {
			return nil, invalidParams("missing connection endpoint; reopen the connection from DBX")
		}
		return existing, nil
	}
	client, buildErr := s.buildClient(request)
	if buildErr != nil {
		return nil, buildErr
	}
	s.mu.Lock()
	previous := s.sessions[connectionID]
	s.sessions[connectionID] = client
	s.mu.Unlock()
	if previous != nil {
		previous.CloseIdleConnections()
	}
	return client, nil
}

func (s *Service) disconnect(request Request) (any, *Error) {
	connectionID := strings.TrimSpace(request.ConnectionID)
	if connectionID == "" {
		if onlyID, _ := s.onlySession(); onlyID != "" {
			connectionID = onlyID
		}
	}
	if connectionID == "" {
		return nil, invalidParams("missing connectionId")
	}
	s.mu.Lock()
	client := s.sessions[connectionID]
	delete(s.sessions, connectionID)
	s.mu.Unlock()
	if client != nil {
		client.CloseIdleConnections()
	}
	return map[string]any{"success": true}, nil
}

func (s *Service) datasources(ctx context.Context, request Request) (any, *Error) {
	client, err := s.session(request.ConnectionID)
	if err != nil {
		return nil, err
	}
	payload, listErr := client.ListDatasources(ctx)
	if listErr != nil {
		return nil, mapError(listErr)
	}
	return payload, nil
}

func (s *Service) activeDatasource(ctx context.Context, request Request) (any, *Error) {
	client, err := s.session(request.ConnectionID)
	if err != nil {
		return nil, err
	}
	category := strings.TrimSpace(request.Category)
	if category == "" {
		category = "logs"
	}
	payload, listErr := client.ActiveDatasources(ctx, category)
	if listErr != nil {
		return nil, mapError(listErr)
	}
	return payload, nil
}

func (s *Service) services(ctx context.Context, request Request) (any, *Error) {
	client, err := s.session(request.ConnectionID)
	if err != nil {
		return nil, err
	}
	query, queryErr := buildMetadataQuery(request)
	if queryErr != nil {
		return nil, queryErr
	}
	payload, listErr := client.ListServices(ctx, query)
	if listErr != nil {
		return nil, mapError(listErr)
	}
	return payload, nil
}

func (s *Service) fields(ctx context.Context, request Request) (any, *Error) {
	client, err := s.session(request.ConnectionID)
	if err != nil {
		return nil, err
	}
	query, queryErr := buildMetadataQuery(request)
	if queryErr != nil {
		return nil, queryErr
	}
	payload, listErr := client.ListFields(ctx, query)
	if listErr != nil {
		return nil, mapError(listErr)
	}
	return payload, nil
}

func (s *Service) search(ctx context.Context, request Request) (any, *Error) {
	client, err := s.session(request.ConnectionID)
	if err != nil {
		return nil, err
	}
	body, bodyErr := buildSearchRequest(request, time.Now())
	if bodyErr != nil {
		return nil, bodyErr
	}
	result, searchErr := client.SearchLogs(ctx, body)
	if searchErr != nil {
		return nil, mapError(searchErr)
	}
	return map[string]any{
		"items":       result.Items,
		"total":       result.Total,
		"has_more":    result.HasMore,
		"next_cursor": result.NextCursor,
	}, nil
}

func (s *Service) logContext(ctx context.Context, request Request) (any, *Error) {
	client, err := s.session(request.ConnectionID)
	if err != nil {
		return nil, err
	}
	body, bodyErr := buildContextRequest(request)
	if bodyErr != nil {
		return nil, bodyErr
	}
	payload, contextErr := client.LogContext(ctx, body)
	if contextErr != nil {
		return nil, mapError(contextErr)
	}
	return payload, nil
}

func (s *Service) traceServices(ctx context.Context, request Request) (any, *Error) {
	client, err := s.session(request.ConnectionID)
	if err != nil {
		return nil, err
	}
	query, queryErr := buildTraceServicesQuery(request, time.Now())
	if queryErr != nil {
		return nil, queryErr
	}
	result, listErr := client.ListTraceServices(ctx, query)
	if listErr != nil {
		return nil, mapError(listErr)
	}
	return result, nil
}

func (s *Service) traces(ctx context.Context, request Request) (any, *Error) {
	client, err := s.session(request.ConnectionID)
	if err != nil {
		return nil, err
	}
	query, queryErr := buildTraceSearchQuery(request, time.Now())
	if queryErr != nil {
		return nil, queryErr
	}
	result, searchErr := client.SearchTraces(ctx, query)
	if searchErr != nil {
		return nil, mapError(searchErr)
	}
	return result, nil
}

func (s *Service) trace(ctx context.Context, request Request) (any, *Error) {
	client, err := s.session(request.ConnectionID)
	if err != nil {
		return nil, err
	}
	traceID, idErr := validateTraceID(request.TraceID)
	if idErr != nil {
		return nil, idErr
	}
	datasource := strings.TrimSpace(request.Datasource)
	if datasource == "" {
		return nil, invalidParams("datasource 不能为空：请先调用 list_datasources 选择 traces 数据源")
	}
	detail, getErr := client.GetTrace(ctx, traceID, datasource)
	if getErr != nil {
		return nil, mapError(getErr)
	}
	return detail, nil
}

func (s *Service) traceLogs(ctx context.Context, request Request) (any, *Error) {
	client, err := s.session(request.ConnectionID)
	if err != nil {
		return nil, err
	}
	traceID, body, bodyErr := buildTraceLogsRequest(request)
	if bodyErr != nil {
		return nil, bodyErr
	}
	result, logsErr := client.GetTraceLogs(ctx, traceID, body)
	if logsErr != nil {
		return nil, mapError(logsErr)
	}
	return result, nil
}

func (s *Service) session(connectionID string) (*loghub.Client, *Error) {
	if strings.TrimSpace(connectionID) == "" {
		if _, client := s.onlySession(); client != nil {
			return client, nil
		}
		return nil, &Error{Code: -32000, Kind: "not_connected", Message: "not_connected: 无法确定连接（未建立或多连接并存），请从 DBX 重新打开该连接"}
	}
	s.mu.Lock()
	client := s.sessions[connectionID]
	s.mu.Unlock()
	if client == nil {
		return nil, &Error{Code: -32000, Kind: "not_connected", Message: "not_connected: 连接尚未建立，请重新打开该 OpsHub 连接"}
	}
	return client, nil
}

func (s *Service) onlySession() (string, *loghub.Client) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.sessions) != 1 {
		return "", nil
	}
	for id, client := range s.sessions {
		return id, client
	}
	return "", nil
}

// buildClient 从连接配置构建客户端；凭证只在内存与插件数据目录中使用，不写日志。
func (s *Service) buildClient(request Request) (*loghub.Client, *Error) {
	baseURL, err := resolveEndpoint(request)
	if err != nil {
		return nil, err
	}
	client, clientErr := loghub.NewClient(loghub.Config{
		BaseURL:            baseURL,
		AccessToken:        connectionAccessToken(request),
		RefreshToken:       connectionRefreshToken(request),
		Timeout:            time.Duration(configInt(request.Connection.ExternalConfig, "timeout_secs", 30)) * time.Second,
		InsecureSkipVerify: configBool(request.Connection.ExternalConfig, "insecure_skip_verify", false),
		TokenStore:         s.tokenStore(),
		StoreKey:           storeKey(request, baseURL),
	})
	if clientErr != nil {
		return nil, mapError(clientErr)
	}
	return client, nil
}

// storeKey 用连接 ID 作 token 落盘键；缺失时退回连接地址，避免多连接互相覆盖。
func storeKey(request Request, baseURL string) string {
	if id := strings.TrimSpace(request.ConnectionID); id != "" {
		return id
	}
	if id := strings.TrimSpace(request.Connection.ID); id != "" {
		return id
	}
	return baseURL
}

// resolveEndpoint 优先使用 base_url；缺失时回退到 DBX 连接的主机与端口。
func resolveEndpoint(request Request) (string, *Error) {
	baseURL := strings.TrimSpace(configString(request.Connection.ExternalConfig, "base_url", ""))
	if baseURL != "" {
		if !strings.Contains(baseURL, "://") {
			baseURL = "https://" + baseURL
		}
		return baseURL, nil
	}
	host := strings.TrimSpace(request.Runtime.Host)
	if host == "" {
		host = strings.TrimSpace(request.Connection.Host)
	}
	if host == "" {
		return "", nil
	}
	scheme := strings.ToLower(configString(request.Connection.ExternalConfig, "scheme", "https"))
	if scheme != "http" && scheme != "https" {
		return "", invalidParams("scheme must be http or https")
	}
	port := request.Runtime.Port
	if port == 0 {
		port = request.Connection.Port
	}
	if port <= 0 {
		if scheme == "https" {
			port = 443
		} else {
			port = 80
		}
	}
	return scheme + "://" + host + ":" + strconv.Itoa(port), nil
}

func connectionAccessToken(request Request) string {
	if token := stringValue(request.Connection.AccessToken); token != "" {
		return token
	}
	if token := configString(request.Connection.ExternalConfig, "access_token", ""); token != "" {
		return token
	}
	return secretValue(request, "access_token", "token")
}

func connectionRefreshToken(request Request) string {
	if token := stringValue(request.Connection.RefreshToken); token != "" {
		return token
	}
	if token := configString(request.Connection.ExternalConfig, "refresh_token", ""); token != "" {
		return token
	}
	return secretValue(request, "refresh_token")
}

// secretValue 依次查连接级与请求级的 secrets 映射。
func secretValue(request Request, keys ...string) string {
	for _, secrets := range []map[string]any{
		request.Connection.Secrets,
		request.Connection.ConnectionSecrets,
		request.Secrets,
	} {
		for _, key := range keys {
			if value := stringValue(secrets[key]); value != "" {
				return value
			}
		}
	}
	return ""
}

func configString(config map[string]any, key, fallback string) string {
	if config == nil {
		return fallback
	}
	if value := stringValue(config[key]); value != "" {
		return value
	}
	return fallback
}

func configInt(config map[string]any, key string, fallback int) int {
	if config == nil {
		return fallback
	}
	switch value := config[key].(type) {
	case float64:
		return int(value)
	case int:
		return value
	case json.Number:
		if parsed, err := value.Int64(); err == nil {
			return int(parsed)
		}
	case string:
		if parsed, err := strconv.Atoi(strings.TrimSpace(value)); err == nil {
			return parsed
		}
	}
	return fallback
}

func configBool(config map[string]any, key string, fallback bool) bool {
	if config == nil {
		return fallback
	}
	switch value := config[key].(type) {
	case bool:
		return value
	case string:
		parsed, err := strconv.ParseBool(value)
		if err == nil {
			return parsed
		}
	case float64:
		return value != 0
	}
	return fallback
}

func stringValue(value any) string {
	switch typed := value.(type) {
	case string:
		return strings.TrimSpace(typed)
	case json.Number:
		return typed.String()
	case float64:
		return strconv.FormatFloat(typed, 'f', -1, 64)
	}
	return ""
}

func mapError(err error) *Error {
	var apiErr *loghub.APIError
	if errors.As(err, &apiErr) {
		code := -32000
		if apiErr.Kind == loghub.KindInvalidConfig {
			code = -32602
		}
		return &Error{Code: code, Kind: string(apiErr.Kind), Message: string(apiErr.Kind) + ": " + apiErr.Message}
	}
	if err == nil {
		return nil
	}
	return &Error{Code: -32000, Kind: "internal", Message: "internal: " + err.Error()}
}

func invalidParams(message string) *Error {
	return &Error{Code: -32602, Kind: "invalid_params", Message: "invalid_params: " + message}
}
