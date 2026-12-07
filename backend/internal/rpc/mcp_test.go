package rpc

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"
)

func TestMCPToolsDeclaredInManifest(t *testing.T) {
	raw, err := os.ReadFile("../../../manifest.json")
	if err != nil {
		t.Fatalf("read manifest: %v", err)
	}
	var manifest struct {
		Contributions []struct {
			Type          string `json:"type"`
			ExternalTools bool   `json:"external_tools"`
			AITools       *bool  `json:"ai_tools"`
			Tools         map[string]struct {
				Toolset string `json:"toolset"`
				Access  string `json:"access"`
			} `json:"tools"`
		} `json:"contributions"`
	}
	if err := json.Unmarshal(raw, &manifest); err != nil {
		t.Fatalf("parse manifest: %v", err)
	}
	var found bool
	for _, contribution := range manifest.Contributions {
		if contribution.Type != "mcp" {
			continue
		}
		found = true
		if !contribution.ExternalTools {
			t.Fatal("mcp.external_tools must be true")
		}
		if contribution.AITools != nil && !*contribution.AITools {
			t.Fatal("mcp.ai_tools must not be false")
		}
		specs := mcpToolSpecs()
		if len(contribution.Tools) != len(specs) {
			t.Fatalf("manifest declares %d tools, sidecar lists %d", len(contribution.Tools), len(specs))
		}
		for _, spec := range specs {
			tool, ok := contribution.Tools[spec.Name]
			if !ok {
				t.Fatalf("tool %s missing from manifest", spec.Name)
			}
			if tool.Access != mcpAccessRead {
				t.Fatalf("tool %s access = %q, want read", spec.Name, tool.Access)
			}
			if supported := spec.Access; supported != "" && supported != mcpAccessRead {
				t.Fatalf("tool %s is not read-scoped", spec.Name)
			}
		}
	}
	if !found {
		t.Fatal("mcp contribution not found")
	}
}

func TestManifestUsesTokenOnlyAuth(t *testing.T) {
	raw, err := os.ReadFile("../../../manifest.json")
	if err != nil {
		t.Fatalf("read manifest: %v", err)
	}
	var manifest struct {
		Contributions []struct {
			Type   string `json:"type"`
			Fields []struct {
				Key      string `json:"key"`
				Required bool   `json:"required"`
			} `json:"fields"`
		} `json:"contributions"`
	}
	if err := json.Unmarshal(raw, &manifest); err != nil {
		t.Fatalf("parse manifest: %v", err)
	}
	for _, contribution := range manifest.Contributions {
		if contribution.Type != "connection-provider" {
			continue
		}
		required := map[string]bool{}
		for _, field := range contribution.Fields {
			if field.Key == "username" || field.Key == "password" {
				t.Fatalf("OpsHub only supports OIDC login; field %q must not be declared", field.Key)
			}
			required[field.Key] = field.Required
		}
		if !required["access_token"] {
			t.Fatal("access_token must be required")
		}
		if required["refresh_token"] {
			t.Fatal("refresh_token must stay optional")
		}
		return
	}
	t.Fatal("connection-provider contribution not found")
}

func TestOnlyReadToolsExposed(t *testing.T) {
	for _, spec := range mcpToolSpecs() {
		if spec.Access != "" && spec.Access != mcpAccessRead {
			t.Fatalf("tool %s must be read-scoped", spec.Name)
		}
	}
	definitions := mcpToolDefinitions()
	if len(definitions) != 8 {
		t.Fatalf("definitions = %d", len(definitions))
	}
	names := map[string]bool{}
	for _, definition := range definitions {
		names[definition["name"].(string)] = true
		annotations, _ := definition["annotations"].(map[string]any)
		if annotations["readOnlyHint"] != true {
			t.Fatalf("tool %v is not read-only", definition["name"])
		}
		schema, _ := definition["inputSchema"].(map[string]any)
		properties, _ := schema["properties"].(map[string]any)
		if _, ok := properties["connectionId"]; !ok {
			t.Fatalf("tool %v misses connectionId", definition["name"])
		}
	}
	for _, expected := range []string{"list_trace_services", "search_traces", "get_trace", "get_trace_logs"} {
		if !names[expected] {
			t.Fatalf("tool %s missing", expected)
		}
	}
}

func TestUnknownToolRejected(t *testing.T) {
	service := NewService()
	result, err := service.mcpCall(context.Background(), Request{Tool: "delete_everything"})
	if err != nil {
		t.Fatalf("mcpCall: %v", err)
	}
	payload, _ := result.(map[string]any)
	if payload["isError"] != true {
		t.Fatalf("result = %+v", result)
	}
}

func TestBuildSearchRequestValidation(t *testing.T) {
	now := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	start := int64(1700000000000)
	end := int64(1700003600000)

	t.Run("valid explicit range", func(t *testing.T) {
		body, err := buildSearchRequest(Request{
			Service:       "svc-a",
			StartTime:     start,
			EndTime:       end,
			Limit:         500,
			SortDirection: "asc",
			Datasource:    "ds-main",
		}, now)
		if err != nil {
			t.Fatalf("buildSearchRequest: %v", err)
		}
		if body.TimeRange.Start == nil || *body.TimeRange.Start != start || body.TimeRange.End == nil || *body.TimeRange.End != end {
			t.Fatalf("time range = %+v", body.TimeRange)
		}
		if body.TimeRange.Relative != nil {
			t.Fatalf("relative = %+v", body.TimeRange.Relative)
		}
		if body.Service == nil || *body.Service != "svc-a" || body.Datasource == nil || *body.Datasource != "ds-main" {
			t.Fatalf("body = %+v", body)
		}
		if body.Limit != 500 || body.Sort.Direction != "asc" || body.Sort.Field != "timestamp" {
			t.Fatalf("body = %+v", body)
		}
	})

	t.Run("relative range normalized", func(t *testing.T) {
		body, err := buildSearchRequest(Request{Service: "svc-a", Relative: "1 h"}, now)
		if err != nil {
			t.Fatalf("buildSearchRequest: %v", err)
		}
		if body.TimeRange.Relative == nil || *body.TimeRange.Relative != "1h" {
			t.Fatalf("relative = %+v", body.TimeRange.Relative)
		}
		if body.TimeRange.Start != nil || body.TimeRange.End != nil {
			t.Fatalf("time range = %+v", body.TimeRange)
		}
	})

	t.Run("default last hour", func(t *testing.T) {
		body, err := buildSearchRequest(Request{Service: "svc-a"}, now)
		if err != nil {
			t.Fatalf("buildSearchRequest: %v", err)
		}
		if body.TimeRange.Start == nil || body.TimeRange.End == nil {
			t.Fatalf("time range = %+v", body.TimeRange)
		}
		if *body.TimeRange.End-*body.TimeRange.Start != int64(time.Hour/time.Millisecond) {
			t.Fatalf("window = %d", *body.TimeRange.End-*body.TimeRange.Start)
		}
		if body.Limit != 100 || body.Sort.Direction != "desc" || len(body.Filters) != 0 {
			t.Fatalf("body = %+v", body)
		}
	})

	t.Run("missing service explains server constraint", func(t *testing.T) {
		_, err := buildSearchRequest(Request{QueryText: "error"}, now)
		if err == nil {
			t.Fatal("expected validation error")
		}
		if !strings.Contains(err.Message, "按服务查询") {
			t.Fatalf("message = %q", err.Message)
		}
	})

	cases := []struct {
		name    string
		request Request
	}{
		{"missing service", Request{}},
		{"query text without service", Request{QueryText: "error"}},
		{"bad limit", Request{Service: "svc", Limit: 50}},
		{"bad direction", Request{Service: "svc", SortDirection: "up"}},
		{"one-sided start", Request{Service: "svc", StartTime: start}},
		{"one-sided end", Request{Service: "svc", EndTime: end}},
		{"end before start", Request{Service: "svc", StartTime: end, EndTime: start}},
		{"relative with explicit", Request{Service: "svc", Relative: "1h", StartTime: start, EndTime: end}},
		{"bad relative", Request{Service: "svc", Relative: "yesterday"}},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			if _, err := buildSearchRequest(testCase.request, now); err == nil {
				t.Fatal("expected validation error")
			}
		})
	}
}

func TestBuildContextRequest(t *testing.T) {
	body, err := buildContextRequest(Request{
		Timestamp:  "2026-11-27T12:00:00Z",
		Labels:     map[string]any{"app": "api"},
		Stream:     "stdout",
		Datasource: "ds-main",
	})
	if err != nil {
		t.Fatalf("buildContextRequest: %v", err)
	}
	if body.Timestamp != time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC).UnixMilli() {
		t.Fatalf("timestamp = %d", body.Timestamp)
	}
	if body.Before != 10 || body.After != 10 {
		t.Fatalf("before/after = %d/%d", body.Before, body.After)
	}
	if body.Datasource == nil || *body.Datasource != "ds-main" || body.Stream != "stdout" {
		t.Fatalf("body = %+v", body)
	}

	if _, err := buildContextRequest(Request{}); err == nil {
		t.Fatal("expected missing timestamp error")
	}
	if _, err := buildContextRequest(Request{Timestamp: 1700000000000, Before: 101}); err == nil {
		t.Fatal("expected before range error")
	}
}

func TestParseTimestamp(t *testing.T) {
	cases := []struct {
		input    any
		expected int64
	}{
		{"2026-11-27T12:00:00Z", time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC).UnixMilli()},
		{"1700000000", 1700000000000},
		{"1700000000000", 1700000000000},
		{float64(1700000000000), 1700000000000},
	}
	for _, testCase := range cases {
		value, ok, err := parseTimestamp(testCase.input)
		if err != nil || !ok || value != testCase.expected {
			t.Fatalf("parseTimestamp(%v) = %d, %v, %v", testCase.input, value, ok, err)
		}
	}
	if _, ok, _ := parseTimestamp(nil); ok {
		t.Fatal("nil should not be a timestamp")
	}
	if _, _, err := parseTimestamp("yesterday"); err == nil {
		t.Fatal("expected invalid timestamp error")
	}
}

func TestBuildMetadataQuery(t *testing.T) {
	query, err := buildMetadataQuery(Request{Datasource: "ds-main", Keyword: "api", Relative: "15m"})
	if err != nil {
		t.Fatalf("buildMetadataQuery: %v", err)
	}
	if query.Datasource != "ds-main" || query.Keyword != "api" {
		t.Fatalf("query = %+v", query)
	}
	if query.End-query.Start != int64(15*time.Minute/time.Millisecond) {
		t.Fatalf("window = %d", query.End-query.Start)
	}
	if _, err := buildMetadataQuery(Request{StartTime: 1700000000000}); err == nil {
		t.Fatal("expected one-sided time error")
	}
}

func TestValidateTraceID(t *testing.T) {
	valid := []string{
		"0123456789abcdef",
		"0123456789abcdef0123456789abcdef",
		strings.Repeat("a", 64),
	}
	for _, value := range valid {
		traceID, err := validateTraceID(value)
		if err != nil || traceID != value {
			t.Fatalf("validateTraceID(%q) = %q, %v", value, traceID, err)
		}
	}
	invalid := []string{"", "short", strings.Repeat("a", 65), "zzzzzzzzzzzzzzzz", "0123-4567-89ab-cdef"}
	for _, value := range invalid {
		if _, err := validateTraceID(value); err == nil {
			t.Fatalf("validateTraceID(%q) should fail", value)
		}
	}
}

func TestBuildTraceSearchQuery(t *testing.T) {
	now := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	start := int64(1700000000000)
	end := int64(1700003600000)

	t.Run("relative with filters", func(t *testing.T) {
		query, err := buildTraceSearchQuery(Request{
			Datasource:  "prod-tempo",
			Service:     "svc-a",
			Operation:   "GET /api",
			MinDuration: "100ms",
			Relative:    "15m",
			Limit:       50,
		}, now)
		if err != nil {
			t.Fatalf("buildTraceSearchQuery: %v", err)
		}
		if query.Relative == nil || *query.Relative != "15m" || query.Start != nil || query.End != nil {
			t.Fatalf("range = %+v", query)
		}
		if query.Datasource != "prod-tempo" || query.Service != "svc-a" || query.Operation != "GET /api" || query.MinDuration != "100ms" || query.Limit != 50 {
			t.Fatalf("query = %+v", query)
		}
	})

	t.Run("explicit range", func(t *testing.T) {
		query, err := buildTraceSearchQuery(Request{
			Datasource: "prod-tempo",
			StartTime:  start,
			EndTime:    end,
			Limit:      100,
		}, now)
		if err != nil {
			t.Fatalf("buildTraceSearchQuery: %v", err)
		}
		if query.Relative != nil || query.Start == nil || *query.Start != start || query.End == nil || *query.End != end {
			t.Fatalf("range = %+v", query)
		}
		if query.Limit != 100 {
			t.Fatalf("limit = %d", query.Limit)
		}
	})

	t.Run("default last hour", func(t *testing.T) {
		query, err := buildTraceSearchQuery(Request{Datasource: "prod-tempo"}, now)
		if err != nil {
			t.Fatalf("buildTraceSearchQuery: %v", err)
		}
		if query.Relative != nil || query.Start == nil || query.End == nil {
			t.Fatalf("range = %+v", query)
		}
		if *query.End-*query.Start != int64(time.Hour/time.Millisecond) {
			t.Fatalf("window = %d", *query.End-*query.Start)
		}
		if query.Limit != 20 {
			t.Fatalf("limit = %d", query.Limit)
		}
	})

	cases := []struct {
		name    string
		request Request
	}{
		{"missing datasource", Request{}},
		{"bad limit", Request{Datasource: "ds", Limit: 10}},
		{"relative with explicit", Request{Datasource: "ds", Relative: "1h", StartTime: start, EndTime: end}},
		{"one-sided start", Request{Datasource: "ds", StartTime: start}},
		{"reversed range", Request{Datasource: "ds", StartTime: end, EndTime: start}},
		{"bad relative", Request{Datasource: "ds", Relative: "yesterday"}},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			if _, err := buildTraceSearchQuery(testCase.request, now); err == nil {
				t.Fatal("expected validation error")
			}
		})
	}
}

func TestBuildTraceServicesQuery(t *testing.T) {
	now := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	query, err := buildTraceServicesQuery(Request{Datasource: "prod-tempo", Relative: "1h"}, now)
	if err != nil {
		t.Fatalf("buildTraceServicesQuery: %v", err)
	}
	if query.Datasource != "prod-tempo" || query.Relative == nil || *query.Relative != "1h" || query.Start != nil || query.End != nil {
		t.Fatalf("query = %+v", query)
	}

	query, err = buildTraceServicesQuery(Request{Datasource: "prod-tempo"}, now)
	if err != nil {
		t.Fatalf("buildTraceServicesQuery: %v", err)
	}
	if query.Relative != nil || query.Start != nil || query.End != nil {
		t.Fatalf("range = %+v", query)
	}

	if _, err := buildTraceServicesQuery(Request{}, now); err == nil {
		t.Fatal("expected missing datasource error")
	}
	if _, err := buildTraceServicesQuery(Request{Datasource: "ds", Relative: "1h", StartTime: 1700000000000, EndTime: 1700003600000}, now); err == nil {
		t.Fatal("expected relative/explicit conflict error")
	}
}

func TestBuildTraceLogsRequest(t *testing.T) {
	traceID := "0123456789abcdef0123456789abcdef"

	id, body, err := buildTraceLogsRequest(Request{TraceID: traceID, TraceDatasource: "prod-tempo"})
	if err != nil {
		t.Fatalf("buildTraceLogsRequest: %v", err)
	}
	if id != traceID || body.TraceDatasource != "prod-tempo" || body.Limit != 100 || body.LogsDatasource != nil {
		t.Fatalf("id = %q, body = %+v", id, body)
	}

	_, body, err = buildTraceLogsRequest(Request{
		TraceID:         traceID,
		TraceDatasource: "prod-tempo",
		LogsDatasource:  "prod-loki",
		Limit:           500,
	})
	if err != nil {
		t.Fatalf("buildTraceLogsRequest: %v", err)
	}
	if body.LogsDatasource == nil || *body.LogsDatasource != "prod-loki" || body.Limit != 500 {
		t.Fatalf("body = %+v", body)
	}

	cases := []struct {
		name    string
		request Request
	}{
		{"missing traceId", Request{TraceDatasource: "ds"}},
		{"invalid traceId", Request{TraceID: "not-a-trace", TraceDatasource: "ds"}},
		{"missing traceDatasource", Request{TraceID: traceID}},
		{"limit too large", Request{TraceID: traceID, TraceDatasource: "ds", Limit: 1001}},
		{"negative limit", Request{TraceID: traceID, TraceDatasource: "ds", Limit: -1}},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			if _, _, err := buildTraceLogsRequest(testCase.request); err == nil {
				t.Fatal("expected validation error")
			}
		})
	}
}
