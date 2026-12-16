package loghub

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
)

type fakeOpsHub struct {
	server        *httptest.Server
	refreshCalls  int
	lastAuth      string
	validTokens   map[string]bool
	searchBody    map[string]any
	contextBody   map[string]any
	lastQuery     url.Values
	traceQuery    url.Values
	traceLogsBody map[string]any
	lastTracePath string
}

func newFakeOpsHub(t *testing.T) *fakeOpsHub {
	t.Helper()
	fake := &fakeOpsHub{validTokens: map[string]bool{}}
	mux := http.NewServeMux()

	mux.HandleFunc("/api/v1/auth/me", func(w http.ResponseWriter, r *http.Request) {
		fake.lastAuth = r.Header.Get("Authorization")
		token := strings.TrimPrefix(fake.lastAuth, "Bearer ")
		if !fake.validTokens[token] {
			w.WriteHeader(http.StatusForbidden)
			writeJSON(w, map[string]any{"detail": "Not authenticated"})
			return
		}
		writeJSON(w, map[string]any{"username": "tester", "name": "测试用户"})
	})
	mux.HandleFunc("/api/v1/auth/refresh", func(w http.ResponseWriter, r *http.Request) {
		fake.refreshCalls++
		var body map[string]string
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body["refresh_token"] == "bad-refresh" {
			w.WriteHeader(http.StatusUnauthorized)
			writeJSON(w, map[string]any{"detail": "refresh token expired"})
			return
		}
		writeJSON(w, map[string]any{
			"access_token":  "fresh-token",
			"refresh_token": "refresh-token-2",
		})
	})
	mux.HandleFunc("/api/v1/loghub/logs/datasources", func(w http.ResponseWriter, r *http.Request) {
		if !fake.authorized(w, r) {
			return
		}
		writeJSON(w, map[string]any{"items": []any{map[string]any{"code": "ds-main", "name": "主数据源"}}, "total": 1})
	})
	mux.HandleFunc("/api/v1/loghub/logs/datasources/active", func(w http.ResponseWriter, r *http.Request) {
		if !fake.authorized(w, r) {
			return
		}
		writeJSON(w, map[string]any{"datasources": []any{map[string]any{"code": "ds-main", "is_default": true}}})
	})
	mux.HandleFunc("/api/v1/loghub/logs/services", func(w http.ResponseWriter, r *http.Request) {
		if !fake.authorized(w, r) {
			return
		}
		fake.lastQuery = r.URL.Query()
		writeJSON(w, map[string]any{"services": []any{
			map[string]any{"name": "svc-a", "namespace": nil, "environments": []any{}},
			map[string]any{"name": "svc-b", "namespace": nil, "environments": []any{}},
		}})
	})
	mux.HandleFunc("/api/v1/loghub/logs/fields", func(w http.ResponseWriter, r *http.Request) {
		if !fake.authorized(w, r) {
			return
		}
		fake.lastQuery = r.URL.Query()
		writeJSON(w, map[string]any{"fields": []any{"service", "level"}})
	})
	mux.HandleFunc("/api/v1/loghub/logs/search", func(w http.ResponseWriter, r *http.Request) {
		if !fake.authorized(w, r) {
			return
		}
		_ = json.NewDecoder(r.Body).Decode(&fake.searchBody)
		writeJSON(w, map[string]any{
			"items":       []any{map[string]any{"timestamp": 1700000000000, "message": "hello"}},
			"total":       42,
			"has_more":    true,
			"next_cursor": "cursor-1",
		})
	})
	mux.HandleFunc("/api/v1/loghub/logs/context", func(w http.ResponseWriter, r *http.Request) {
		if !fake.authorized(w, r) {
			return
		}
		_ = json.NewDecoder(r.Body).Decode(&fake.contextBody)
		writeJSON(w, map[string]any{
			"before": []any{map[string]any{"message": "before"}},
			"after":  []any{map[string]any{"message": "target"}, map[string]any{"message": "after"}},
		})
	})
	mux.HandleFunc("/api/v1/loghub/traces", func(w http.ResponseWriter, r *http.Request) {
		if !fake.authorized(w, r) {
			return
		}
		fake.traceQuery = r.URL.Query()
		writeJSON(w, map[string]any{
			"traces": []any{map[string]any{
				"trace_id":       "0123456789abcdef",
				"root_service":   "svc-a",
				"root_operation": "GET /api",
				"start_time_ms":  1700000000000,
				"duration_ms":    12,
				"service_count":  2,
				"span_count":     5,
				"has_error":      true,
			}},
			"total": 1,
			"limit": 50,
			"error": nil,
		})
	})
	mux.HandleFunc("/api/v1/loghub/traces/services", func(w http.ResponseWriter, r *http.Request) {
		if !fake.authorized(w, r) {
			return
		}
		fake.traceQuery = r.URL.Query()
		writeJSON(w, map[string]any{"services": []any{"svc-a", "svc-b"}, "error": nil})
	})
	mux.HandleFunc("/api/v1/loghub/traces/", func(w http.ResponseWriter, r *http.Request) {
		if !fake.authorized(w, r) {
			return
		}
		fake.lastTracePath = r.URL.Path
		rest := strings.TrimPrefix(r.URL.Path, "/api/v1/loghub/traces/")
		if strings.HasSuffix(rest, "/logs") {
			fake.traceQuery = r.URL.Query()
			_ = json.NewDecoder(r.Body).Decode(&fake.traceLogsBody)
			writeJSON(w, map[string]any{
				"trace_id": strings.TrimSuffix(rest, "/logs"),
				"logs":     []any{map[string]any{"timestamp": 1700000000000, "message": "trace log"}},
				"error":    nil,
			})
			return
		}
		fake.traceQuery = r.URL.Query()
		writeJSON(w, map[string]any{
			"trace_id":      rest,
			"start_time_ms": 1700000000000,
			"duration_ms":   12,
			"span_count":    1,
			"service_count": 1,
			"has_error":     false,
			"services":      []any{map[string]any{"service": "svc-a"}},
			"spans": []any{map[string]any{
				"span_id":        "span-1",
				"parent_span_id": "",
				"trace_id":       rest,
				"operation":      "GET /api",
				"service":        "svc-a",
				"kind":           "server",
				"start_time_ms":  1700000000000,
				"duration_ms":    12,
				"status":         map[string]any{"code": 0, "message": ""},
				"tags":           map[string]any{"http.method": "GET"},
				"service_tags":   map[string]any{"env": "prod"},
			}},
		})
	})

	fake.server = httptest.NewServer(mux)
	t.Cleanup(fake.server.Close)
	return fake
}

func (f *fakeOpsHub) authorized(w http.ResponseWriter, r *http.Request) bool {
	f.lastAuth = r.Header.Get("Authorization")
	token := strings.TrimPrefix(f.lastAuth, "Bearer ")
	if f.validTokens[token] {
		return true
	}
	w.WriteHeader(http.StatusUnauthorized)
	writeJSON(w, map[string]any{"detail": "未登录或会话已失效"})
	return false
}

func writeJSON(w http.ResponseWriter, payload any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(payload)
}

func newTestClient(t *testing.T, fake *fakeOpsHub, cfg Config) *Client {
	t.Helper()
	cfg.BaseURL = fake.server.URL
	client, err := NewClient(cfg)
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	return client
}

func TestAccessTokenPassthrough(t *testing.T) {
	fake := newFakeOpsHub(t)
	fake.validTokens["test-token"] = true
	client := newTestClient(t, fake, Config{AccessToken: "test-token"})

	if client.BaseURL() != fake.server.URL+"/api/v1/loghub" {
		t.Fatalf("baseURL = %q", client.BaseURL())
	}
	payload, err := client.ListDatasources(context.Background())
	if err != nil {
		t.Fatalf("ListDatasources: %v", err)
	}
	object, _ := payload.(map[string]any)
	if len(object["items"].([]any)) != 1 {
		t.Fatalf("payload = %+v", payload)
	}
	if fake.lastAuth != "Bearer test-token" {
		t.Fatalf("auth = %q", fake.lastAuth)
	}

	user, err := client.GetCurrentUser(context.Background())
	if err != nil {
		t.Fatalf("GetCurrentUser: %v", err)
	}
	object, _ = user.(map[string]any)
	if object["username"] != "tester" {
		t.Fatalf("user = %+v", user)
	}
}

func TestRefreshAfterUnauthorized(t *testing.T) {
	fake := newFakeOpsHub(t)
	fake.validTokens["fresh-token"] = true
	client := newTestClient(t, fake, Config{
		AccessToken:  "expired-token",
		RefreshToken: "refresh-token",
	})

	if _, err := client.ListDatasources(context.Background()); err != nil {
		t.Fatalf("ListDatasources: %v", err)
	}
	if fake.refreshCalls != 1 {
		t.Fatalf("refresh calls = %d, want 1", fake.refreshCalls)
	}
	if fake.lastAuth != "Bearer fresh-token" {
		t.Fatalf("auth = %q", fake.lastAuth)
	}
}

func TestSearchRequestBody(t *testing.T) {
	fake := newFakeOpsHub(t)
	fake.validTokens["test-token"] = true
	client := newTestClient(t, fake, Config{AccessToken: "test-token"})

	service := "svc-a"
	query := "error"
	datasource := "ds-main"
	start := int64(1700000000000)
	end := int64(1700003600000)
	result, err := client.SearchLogs(context.Background(), SearchRequest{
		TimeRange:  TimeRange{Start: &start, End: &end},
		Service:    &service,
		QueryText:  &query,
		Filters:    []any{},
		Limit:      500,
		Sort:       Sort{Field: "timestamp", Direction: "asc"},
		Datasource: &datasource,
	})
	if err != nil {
		t.Fatalf("SearchLogs: %v", err)
	}
	if !result.HasMore || len(result.Items) != 1 {
		t.Fatalf("result = %+v", result)
	}
	if result.Total == nil || *result.Total != 42 {
		t.Fatalf("total = %+v", result.Total)
	}
	if result.NextCursor != "cursor-1" {
		t.Fatalf("next_cursor = %+v", result.NextCursor)
	}

	body := fake.searchBody
	tr := body["time_range"].(map[string]any)
	if tr["relative"] != nil {
		t.Fatalf("time_range = %+v", tr)
	}
	if _, exists := tr["preset"]; exists {
		t.Fatalf("preset must be omitted when unused: %+v", tr)
	}
	if tr["start"].(float64) != float64(start) || tr["end"].(float64) != float64(end) {
		t.Fatalf("time_range = %+v", tr)
	}
	if body["service"] != "svc-a" || body["query_text"] != "error" || body["datasource"] != "ds-main" {
		t.Fatalf("body = %+v", body)
	}
	if filters, ok := body["filters"].([]any); !ok || len(filters) != 0 {
		t.Fatalf("filters = %+v", body["filters"])
	}
	if body["limit"].(float64) != 500 {
		t.Fatalf("limit = %+v", body["limit"])
	}
	sort := body["sort"].(map[string]any)
	if sort["field"] != "timestamp" || sort["direction"] != "asc" {
		t.Fatalf("sort = %+v", sort)
	}
}

func TestSearchRelativeBody(t *testing.T) {
	fake := newFakeOpsHub(t)
	fake.validTokens["test-token"] = true
	client := newTestClient(t, fake, Config{AccessToken: "test-token"})

	relative := "15m"
	if _, err := client.SearchLogs(context.Background(), SearchRequest{
		TimeRange: TimeRange{Relative: &relative},
		Service:   strPtr("svc-a"),
		Filters:   []any{},
		Limit:     100,
		Sort:      Sort{Field: "timestamp", Direction: "desc"},
	}); err != nil {
		t.Fatalf("SearchLogs: %v", err)
	}
	tr := fake.searchBody["time_range"].(map[string]any)
	if tr["relative"] != "15m" || tr["start"] != nil || tr["end"] != nil {
		t.Fatalf("time_range = %+v", tr)
	}
	if _, exists := tr["preset"]; exists {
		t.Fatalf("preset must be omitted when unused: %+v", tr)
	}
	if fake.searchBody["datasource"] != nil || fake.searchBody["query_text"] != nil {
		t.Fatalf("body = %+v", fake.searchBody)
	}
}

func TestContextRequestBody(t *testing.T) {
	fake := newFakeOpsHub(t)
	fake.validTokens["test-token"] = true
	client := newTestClient(t, fake, Config{AccessToken: "test-token"})

	datasource := "ds-main"
	if _, err := client.LogContext(context.Background(), ContextRequest{
		Timestamp:  1700000000000,
		Labels:     map[string]any{"app": "api"},
		Stream:     "stdout",
		Before:     5,
		After:      7,
		Datasource: &datasource,
	}); err != nil {
		t.Fatalf("LogContext: %v", err)
	}
	body := fake.contextBody
	if body["timestamp"].(float64) != 1700000000000 || body["stream"] != "stdout" {
		t.Fatalf("body = %+v", body)
	}
	if labels := body["labels"].(map[string]any); labels["app"] != "api" {
		t.Fatalf("labels = %+v", labels)
	}
	if body["before"].(float64) != 5 || body["after"].(float64) != 7 || body["datasource"] != "ds-main" {
		t.Fatalf("body = %+v", body)
	}
}

func TestMetadataQueryValues(t *testing.T) {
	fake := newFakeOpsHub(t)
	fake.validTokens["test-token"] = true
	client := newTestClient(t, fake, Config{AccessToken: "test-token"})

	if _, err := client.ListServices(context.Background(), MetadataQuery{
		Datasource: "ds-main",
		Service:    "svc-a",
		Keyword:    "api",
		Start:      1700000000000,
		End:        1700003600000,
	}); err != nil {
		t.Fatalf("ListServices: %v", err)
	}
	query := fake.lastQuery
	if query.Get("datasource") != "ds-main" || query.Get("service") != "svc-a" || query.Get("keyword") != "api" {
		t.Fatalf("query = %v", query)
	}
	if query.Get("start") != "1700000000000" || query.Get("end") != "1700003600000" {
		t.Fatalf("query = %v", query)
	}
}

func TestUnauthorizedWithoutRefreshGivesGuidance(t *testing.T) {
	fake := newFakeOpsHub(t)
	client := newTestClient(t, fake, Config{AccessToken: "bad-token"})

	_, err := client.ListDatasources(context.Background())
	if err == nil {
		t.Fatal("expected error")
	}
	if !IsKind(err, KindAuth) {
		t.Fatalf("kind = %v, err = %v", err, err)
	}
	if !strings.Contains(err.Error(), "opshub_access_token") || !strings.Contains(err.Error(), "refresh_token") {
		t.Fatalf("message = %q", err.Error())
	}
}

func TestExpiredRefreshTokenGivesGuidance(t *testing.T) {
	fake := newFakeOpsHub(t)
	client := newTestClient(t, fake, Config{
		AccessToken:  "expired-token",
		RefreshToken: "bad-refresh",
	})

	_, err := client.ListDatasources(context.Background())
	if err == nil {
		t.Fatal("expected error")
	}
	if !strings.Contains(err.Error(), "opshub_access_token") || !strings.Contains(err.Error(), "refresh token expired") {
		t.Fatalf("message = %q", err.Error())
	}
}

func TestCurrentUserRefreshesOnForbidden(t *testing.T) {
	fake := newFakeOpsHub(t)
	fake.validTokens["fresh-token"] = true
	client := newTestClient(t, fake, Config{
		AccessToken:  "expired-token",
		RefreshToken: "refresh-token",
	})

	user, err := client.GetCurrentUser(context.Background())
	if err != nil {
		t.Fatalf("GetCurrentUser: %v", err)
	}
	object, _ := user.(map[string]any)
	if object["username"] != "tester" {
		t.Fatalf("user = %+v", user)
	}
	if fake.refreshCalls != 1 {
		t.Fatalf("refresh calls = %d, want 1", fake.refreshCalls)
	}
}

func TestRefreshTokenOnly(t *testing.T) {
	fake := newFakeOpsHub(t)
	fake.validTokens["fresh-token"] = true
	client := newTestClient(t, fake, Config{RefreshToken: "refresh-token"})

	if _, err := client.ListDatasources(context.Background()); err != nil {
		t.Fatalf("ListDatasources: %v", err)
	}
	if fake.refreshCalls != 1 {
		t.Fatalf("refresh calls = %d, want 1", fake.refreshCalls)
	}
	if fake.lastAuth != "Bearer fresh-token" {
		t.Fatalf("auth = %q", fake.lastAuth)
	}
}

func TestNewClientValidation(t *testing.T) {
	if _, err := NewClient(Config{BaseURL: "not-a-url", AccessToken: "x"}); err == nil {
		t.Fatal("expected invalid base url error")
	}
	if _, err := NewClient(Config{BaseURL: "https://example.com"}); err == nil {
		t.Fatal("expected missing access token error")
	} else if !strings.Contains(err.Error(), "localStorage") {
		t.Fatalf("message = %q", err.Error())
	}
}

func TestNormalizeBaseURL(t *testing.T) {
	cases := map[string]string{
		"https://opshub.example.com":               "https://opshub.example.com/api/v1/loghub",
		"https://opshub.example.com/":              "https://opshub.example.com/api/v1/loghub",
		"https://opshub.example.com/api/v1":        "https://opshub.example.com/api/v1/loghub",
		"https://opshub.example.com/api/v1/loghub": "https://opshub.example.com/api/v1/loghub",
		"http://127.0.0.1:8080/api/v1/loghub/":     "http://127.0.0.1:8080/api/v1/loghub",
	}
	for input, expected := range cases {
		base, _, err := normalizeBaseURL(input)
		if err != nil {
			t.Fatalf("normalizeBaseURL(%q): %v", input, err)
		}
		if base != expected {
			t.Fatalf("normalizeBaseURL(%q) = %q, want %q", input, base, expected)
		}
	}
}

func strPtr(value string) *string { return &value }

func TestSearchTracesQuery(t *testing.T) {
	fake := newFakeOpsHub(t)
	fake.validTokens["test-token"] = true
	client := newTestClient(t, fake, Config{AccessToken: "test-token"})

	relative := "15m"
	result, err := client.SearchTraces(context.Background(), TraceSearchQuery{
		Datasource:  "prod-tempo",
		Service:     "svc-a",
		Operation:   "GET /api",
		MinDuration: "100ms",
		Relative:    &relative,
		Limit:       50,
	})
	if err != nil {
		t.Fatalf("SearchTraces: %v", err)
	}
	if len(result.Traces) != 1 || result.Total != 1 || result.Limit != 50 {
		t.Fatalf("result = %+v", result)
	}
	if result.Traces[0].TraceID != "0123456789abcdef" || !result.Traces[0].HasError {
		t.Fatalf("trace = %+v", result.Traces[0])
	}
	query := fake.traceQuery
	if query.Get("datasource") != "prod-tempo" || query.Get("service") != "svc-a" || query.Get("operation") != "GET /api" {
		t.Fatalf("query = %v", query)
	}
	if query.Get("min_duration") != "100ms" || query.Get("relative") != "15m" || query.Get("limit") != "50" {
		t.Fatalf("query = %v", query)
	}
	if query.Get("start") != "" || query.Get("end") != "" {
		t.Fatalf("query = %v", query)
	}

	start := int64(1700000000000)
	end := int64(1700003600000)
	if _, err := client.SearchTraces(context.Background(), TraceSearchQuery{
		Datasource: "prod-tempo",
		Start:      &start,
		End:        &end,
		Limit:      100,
	}); err != nil {
		t.Fatalf("SearchTraces explicit: %v", err)
	}
	query = fake.traceQuery
	if query.Get("start") != "1700000000000" || query.Get("end") != "1700003600000" || query.Get("relative") != "" {
		t.Fatalf("query = %v", query)
	}
}

func TestListTraceServicesQuery(t *testing.T) {
	fake := newFakeOpsHub(t)
	fake.validTokens["test-token"] = true
	client := newTestClient(t, fake, Config{AccessToken: "test-token"})

	relative := "1h"
	result, err := client.ListTraceServices(context.Background(), TraceServicesQuery{
		Datasource: "prod-tempo",
		Relative:   &relative,
	})
	if err != nil {
		t.Fatalf("ListTraceServices: %v", err)
	}
	if len(result.Services) != 2 || result.Services[0] != "svc-a" {
		t.Fatalf("result = %+v", result)
	}
	query := fake.traceQuery
	if query.Get("datasource") != "prod-tempo" || query.Get("relative") != "1h" {
		t.Fatalf("query = %v", query)
	}
}

func TestGetTrace(t *testing.T) {
	fake := newFakeOpsHub(t)
	fake.validTokens["test-token"] = true
	client := newTestClient(t, fake, Config{AccessToken: "test-token"})

	traceID := "0123456789abcdef0123456789abcdef"
	detail, err := client.GetTrace(context.Background(), traceID, "prod-tempo")
	if err != nil {
		t.Fatalf("GetTrace: %v", err)
	}
	if detail.TraceID != traceID || len(detail.Spans) != 1 || detail.Spans[0].Operation != "GET /api" {
		t.Fatalf("detail = %+v", detail)
	}
	if detail.Spans[0].Tags["http.method"] != "GET" || detail.Spans[0].ServiceTags["env"] != "prod" {
		t.Fatalf("span = %+v", detail.Spans[0])
	}
	if fake.lastTracePath != "/api/v1/loghub/traces/"+traceID {
		t.Fatalf("path = %q", fake.lastTracePath)
	}
	if fake.traceQuery.Get("datasource") != "prod-tempo" {
		t.Fatalf("query = %v", fake.traceQuery)
	}
}

func TestTraceLogsRequestBody(t *testing.T) {
	fake := newFakeOpsHub(t)
	fake.validTokens["test-token"] = true
	client := newTestClient(t, fake, Config{AccessToken: "test-token"})

	traceID := "0123456789abcdef0123456789abcdef"
	logsDatasource := "prod-loki"
	result, err := client.GetTraceLogs(context.Background(), traceID, TraceLogsRequest{
		TraceDatasource: "prod-tempo",
		LogsDatasource:  &logsDatasource,
		Limit:           100,
	})
	if err != nil {
		t.Fatalf("GetTraceLogs: %v", err)
	}
	if result.TraceID != traceID || len(result.Logs) != 1 {
		t.Fatalf("result = %+v", result)
	}
	body := fake.traceLogsBody
	if body["trace_datasource"] != "prod-tempo" || body["logs_datasource"] != "prod-loki" {
		t.Fatalf("body = %+v", body)
	}
	if body["limit"].(float64) != 100 {
		t.Fatalf("limit = %+v", body["limit"])
	}
	if fake.lastTracePath != "/api/v1/loghub/traces/"+traceID+"/logs" {
		t.Fatalf("path = %q", fake.lastTracePath)
	}
}

// 刷新后落盘的 token 必须在 sidecar 重启（新建 Client）后仍然生效：
// OpsHub 轮换 refresh_token 后，DBX 重新下发的还是旧的配置值。
func TestRefreshedTokenSurvivesRestart(t *testing.T) {
	fake := newFakeOpsHub(t)
	fake.validTokens["fresh-token"] = true
	store := NewFileTokenStore(filepath.Join(t.TempDir(), "token.json"))
	cfg := Config{
		AccessToken:  "stale-token",
		RefreshToken: "old-refresh",
		TokenStore:   store,
		StoreKey:     "conn-1",
	}

	first := newTestClient(t, fake, cfg)
	if _, err := first.ListDatasources(context.Background()); err != nil {
		t.Fatalf("ListDatasources: %v", err)
	}
	if fake.refreshCalls != 1 {
		t.Fatalf("refresh calls = %d, want 1", fake.refreshCalls)
	}

	// 重启：DBX 仍下发旧配置，但应直接用落盘的 fresh-token，不再刷新。
	restarted := newTestClient(t, fake, cfg)
	if _, err := restarted.ListDatasources(context.Background()); err != nil {
		t.Fatalf("ListDatasources after restart: %v", err)
	}
	if fake.refreshCalls != 1 {
		t.Fatalf("refresh calls after restart = %d, want 1 (stored token should be reused)", fake.refreshCalls)
	}
	if fake.lastAuth != "Bearer fresh-token" {
		t.Fatalf("auth after restart = %q", fake.lastAuth)
	}
}

// 用户重贴 token 时（配置凭证变化），旧落盘值必须失效，不能盖住新凭证。
func TestChangedConfigDropsStoredToken(t *testing.T) {
	fake := newFakeOpsHub(t)
	fake.validTokens["fresh-token"] = true
	fake.validTokens["pasted-token"] = true
	store := NewFileTokenStore(filepath.Join(t.TempDir(), "token.json"))

	first := newTestClient(t, fake, Config{
		AccessToken:  "stale-token",
		RefreshToken: "old-refresh",
		TokenStore:   store,
		StoreKey:     "conn-1",
	})
	if _, err := first.ListDatasources(context.Background()); err != nil {
		t.Fatalf("ListDatasources: %v", err)
	}

	replaced := newTestClient(t, fake, Config{
		AccessToken:  "pasted-token",
		RefreshToken: "pasted-refresh",
		TokenStore:   store,
		StoreKey:     "conn-1",
	})
	if _, err := replaced.ListDatasources(context.Background()); err != nil {
		t.Fatalf("ListDatasources after repaste: %v", err)
	}
	if fake.lastAuth != "Bearer pasted-token" {
		t.Fatalf("auth = %q, want pasted token", fake.lastAuth)
	}
	if access, _ := store.Load("conn-1", "pasted-token", "pasted-refresh"); access != "" {
		t.Fatalf("stored token should be dropped, got %q", access)
	}
}
