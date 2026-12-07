package rpc

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/jianfeigan/dbx-plugin-loghub/internal/loghub"
)

const (
	mcpToolListDatasources   = "list_datasources"
	mcpToolListServices      = "list_services"
	mcpToolSearchLogs        = "search_logs"
	mcpToolGetLogContext     = "get_log_context"
	mcpToolListTraceServices = "list_trace_services"
	mcpToolSearchTraces      = "search_traces"
	mcpToolGetTrace          = "get_trace"
	mcpToolGetTraceLogs      = "get_trace_logs"
	mcpAccessRead            = "read"
)

type mcpToolSpec struct {
	Name        string
	Description string
	Schema      map[string]any
	Access      string
}

func mcpToolSpecs() []mcpToolSpec {
	return []mcpToolSpec{
		{
			Name: mcpToolListDatasources,
			Description: "列出 OpsHub 日志系统已配置的数据源（只读）。" +
				"返回结构通常为 {items:[...],total:N}，其中的 code 字段可作为 search_logs / list_services 的 datasource。",
			Schema: mcpSchema(nil),
		},
		{
			Name:        mcpToolListServices,
			Description: "列出数据源下可查询的服务（只读）。可只传 datasource；服务名用于 search_logs 的 service。",
			Schema: mcpSchema(map[string]any{
				"datasource": mcpStringProp("数据源 code，来自 list_datasources；不传则使用当前激活数据源。"),
				"keyword":    mcpStringProp("可选，按服务名关键字过滤。"),
				"relative":   mcpStringProp("可选，相对时间范围，如 15m、1h、1d；与 startTime/endTime 互斥。"),
				"startTime":  mcpTimeProp("可选，开始时间：epoch 毫秒、10 位秒或 RFC3339；需与 endTime 同时提供。"),
				"endTime":    mcpTimeProp("可选，结束时间；需与 startTime 同时提供。"),
			}),
		},
		{
			Name: mcpToolSearchLogs,
			Description: "查询 OpsHub 日志（只读）。service 必填（OpsHub 要求按服务查询，防止全量扫描），queryText 可选；" +
				"未指定时间时默认最近 1 小时；返回原始 items、total 与 has_more，单次最多 2000 条。",
			Schema: mcpSchema(map[string]any{
				"service":       mcpStringProp("服务名，必填；来自 list_services。"),
				"queryText":     mcpStringProp("可选，日志关键字过滤。"),
				"relative":      mcpStringProp("相对时间范围，如 15m、1h、1d；与 startTime/endTime 互斥。"),
				"startTime":     mcpTimeProp("开始时间：epoch 毫秒、10 位秒或 RFC3339；需与 endTime 同时提供。"),
				"endTime":       mcpTimeProp("结束时间；需与 startTime 同时提供。"),
				"datasource":    mcpStringProp("数据源 code，来自 list_datasources；不传则使用当前激活数据源。"),
				"limit":         mcpEnumIntProp("返回条数，仅支持 100、500、1000、2000，默认 100。", []int{100, 500, 1000, 2000}),
				"sortDirection": mcpEnumStringProp("时间排序方向，默认 desc。", []string{"asc", "desc"}),
			}, "service"),
		},
		{
			Name: mcpToolGetLogContext,
			Description: "获取单条日志前后若干行的上下文（只读）。" +
				"timestamp / labels / stream 取自 search_logs 返回的对应日志项。",
			Schema: mcpSchema(map[string]any{
				"timestamp":  mcpTimeProp("日志时间戳：epoch 毫秒、10 位秒或 RFC3339。"),
				"labels":     mcpObjectProp("日志标签对象，取自返回项的 labels。"),
				"stream":     mcpStringProp("日志流标识，取自返回项的 stream。"),
				"datasource": mcpStringProp("数据源 code；不传则使用当前激活数据源。"),
				"before":     mcpIntProp("向前返回的行数，默认 10，范围 0-100。", 0, 100),
				"after":      mcpIntProp("向后返回的行数，默认 10，范围 0-100。", 0, 100),
			}, "timestamp"),
		},
		{
			Name: mcpToolListTraceServices,
			Description: "列出 traces 数据源下可查询的服务（只读）。datasource 必填（如 prod-tempo）；" +
				"relative 与 startTime/endTime 互斥，都不传时不限制时间。",
			Schema: mcpSchema(map[string]any{
				"datasource": mcpStringProp("traces 数据源 code，来自 list_datasources；必填。"),
				"relative":   mcpStringProp("可选，相对时间范围，如 15m、1h；与 startTime/endTime 互斥。"),
				"startTime":  mcpTimeProp("可选，开始时间：epoch 毫秒、10 位秒或 RFC3339；需与 endTime 同时提供。"),
				"endTime":    mcpTimeProp("可选，结束时间；需与 startTime 同时提供。"),
			}, "datasource"),
		},
		{
			Name: mcpToolSearchTraces,
			Description: "搜索链路追踪（只读）。datasource 必填；service/operation/minDuration 可选；" +
				"relative 与 startTime/endTime 互斥，未给时间默认最近 1 小时；limit 仅 20/50/100；" +
				"返回 traces、total、limit 与服务端 error 字段。",
			Schema: mcpSchema(map[string]any{
				"datasource":  mcpStringProp("traces 数据源 code，来自 list_datasources；必填。"),
				"service":     mcpStringProp("可选，服务名过滤。"),
				"operation":   mcpStringProp("可选，操作名过滤。"),
				"minDuration": mcpStringProp("可选，最小耗时，如 100ms、1s。"),
				"relative":    mcpStringProp("可选，相对时间范围，如 15m、1h；与 startTime/endTime 互斥。"),
				"startTime":   mcpTimeProp("可选，开始时间：epoch 毫秒、10 位秒或 RFC3339；需与 endTime 同时提供。"),
				"endTime":     mcpTimeProp("可选，结束时间；需与 startTime 同时提供。"),
				"limit":       mcpEnumIntProp("返回条数，仅支持 20、50、100，默认 20。", []int{20, 50, 100}),
			}, "datasource"),
		},
		{
			Name: mcpToolGetTrace,
			Description: "查看单条 trace 详情（只读），返回完整 spans、tags、服务列表与状态；" +
				"traceId 需为 16-64 位十六进制。",
			Schema: mcpSchema(map[string]any{
				"traceId":    mcpStringProp("trace ID，16-64 位十六进制，来自 search_traces。"),
				"datasource": mcpStringProp("traces 数据源 code，来自 list_datasources；必填。"),
			}, "traceId", "datasource"),
		},
		{
			Name: mcpToolGetTraceLogs,
			Description: "查询 trace 关联日志（只读）。traceId 与 traceDatasource 必填；logsDatasource 可选；" +
				"Tempo 未配置关联日志源时返回 error 字段。",
			Schema: mcpSchema(map[string]any{
				"traceId":         mcpStringProp("trace ID，16-64 位十六进制。"),
				"traceDatasource": mcpStringProp("traces 数据源 code，必填。"),
				"logsDatasource":  mcpStringProp("可选，日志数据源 code；不传由服务端决定。"),
				"limit":           mcpIntProp("返回日志条数，默认 100，范围 1-1000。", 1, 1000),
			}, "traceId", "traceDatasource"),
		},
	}
}

func mcpToolDefinitions() []map[string]any {
	specs := mcpToolSpecs()
	definitions := make([]map[string]any, 0, len(specs))
	for _, spec := range specs {
		definitions = append(definitions, map[string]any{
			"name":        spec.Name,
			"description": spec.Description,
			"inputSchema": spec.Schema,
			"annotations": map[string]any{"readOnlyHint": true},
		})
	}
	return definitions
}

var mcpToolNames = func() map[string]struct{} {
	names := map[string]struct{}{}
	for _, spec := range mcpToolSpecs() {
		names[spec.Name] = struct{}{}
	}
	return names
}()

func mcpToolsResult() map[string]any {
	return map[string]any{"tools": mcpToolDefinitions()}
}

// mcpCall 是 MCP 桥接入口；只做白名单分发，不把 tool 当作任意 RPC 方法名透传。
func (s *Service) mcpCall(ctx context.Context, request Request) (any, *Error) {
	tool := strings.TrimSpace(request.Tool)
	if _, known := mcpToolNames[tool]; !known {
		return mcpErrorResult(fmt.Sprintf("未知的 MCP 工具: %s", tool)), nil
	}

	var args Request
	if len(bytes.TrimSpace(request.Arguments)) > 0 {
		if err := json.Unmarshal(request.Arguments, &args); err != nil {
			return mcpErrorResult("参数格式错误: " + err.Error()), nil
		}
	}

	if lifecycle := bytes.TrimSpace(request.Lifecycle); len(lifecycle) > 0 && string(lifecycle) != "null" {
		var connection Request
		if err := json.Unmarshal(lifecycle, &connection); err != nil {
			return mcpErrorResult("连接生命周期参数格式错误: " + err.Error()), nil
		}
		connection.ConnectionID = firstNonEmpty(connection.ConnectionID, connection.Connection.ID, args.ConnectionID)
		if _, connectErr := s.connect(ctx, connection); connectErr != nil {
			return mcpErrorResult(connectErr.Message), nil
		}
		if args.ConnectionID == "" {
			args.ConnectionID = connection.ConnectionID
		}
	}
	if args.ConnectionID == "" {
		if onlyID, _ := s.onlySession(); onlyID != "" {
			args.ConnectionID = onlyID
		}
	}
	if args.ConnectionID == "" {
		return mcpErrorResult("缺少 OpsHub 连接：请先在 DBX 中打开该连接，再调用本工具"), nil
	}

	switch tool {
	case mcpToolListDatasources:
		return mcpDispatchResult(s.datasources(ctx, args))
	case mcpToolListServices:
		return mcpDispatchResult(s.services(ctx, args))
	case mcpToolSearchLogs:
		return mcpDispatchResult(s.search(ctx, args))
	case mcpToolGetLogContext:
		return mcpDispatchResult(s.logContext(ctx, args))
	case mcpToolListTraceServices:
		return mcpDispatchResult(s.traceServices(ctx, args))
	case mcpToolSearchTraces:
		return mcpDispatchResult(s.traces(ctx, args))
	case mcpToolGetTrace:
		return mcpDispatchResult(s.trace(ctx, args))
	case mcpToolGetTraceLogs:
		return mcpDispatchResult(s.traceLogs(ctx, args))
	default:
		return mcpErrorResult(fmt.Sprintf("未实现的 MCP 工具: %s", tool)), nil
	}
}

func mcpDispatchResult(result any, rpcErr *Error) (any, *Error) {
	if rpcErr != nil {
		return mcpErrorResult(rpcErr.Message), nil
	}
	return mcpTextResult(result), nil
}

func mcpTextResult(value any) map[string]any {
	text := "{}"
	if value != nil {
		if data, err := json.Marshal(value); err == nil {
			text = string(data)
		}
	}
	return map[string]any{"content": []map[string]any{{"type": "text", "text": text}}}
}

func mcpErrorResult(message string) map[string]any {
	return map[string]any{
		"content": []map[string]any{{"type": "text", "text": message}},
		"isError": true,
	}
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if trimmed := strings.TrimSpace(value); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

// ---------- 参数校验 ----------

var allowedLimits = map[int]struct{}{100: {}, 500: {}, 1000: {}, 2000: {}}

var relativePattern = regexp.MustCompile(`^(\d+)\s*([smhd])$`)

var traceIDPattern = regexp.MustCompile(`^[0-9a-fA-F]{16,64}$`)

var traceLimits = map[int]struct{}{20: {}, 50: {}, 100: {}}

// buildSearchRequest 生成与线上前端一致的请求体，并做参数校验。
func buildSearchRequest(request Request, now time.Time) (loghub.SearchRequest, *Error) {
	service := strings.TrimSpace(request.Service)
	queryText := strings.TrimSpace(request.QueryText)
	if service == "" {
		return loghub.SearchRequest{}, invalidParams("service 不能为空：OpsHub 要求按服务查询（防止全量扫描），服务名来自 list_services")
	}

	limit := request.Limit
	if limit == 0 {
		limit = 100
	}
	if _, ok := allowedLimits[limit]; !ok {
		return loghub.SearchRequest{}, invalidParams("limit 仅支持 100、500、1000、2000")
	}

	direction := strings.ToLower(strings.TrimSpace(request.SortDirection))
	if direction == "" {
		direction = "desc"
	}
	if direction != "asc" && direction != "desc" {
		return loghub.SearchRequest{}, invalidParams("sortDirection 仅支持 asc 或 desc")
	}

	var timeRange loghub.TimeRange
	if relative := strings.TrimSpace(request.Relative); relative != "" {
		if hasTimeValue(request.StartTime) || hasTimeValue(request.EndTime) {
			return loghub.SearchRequest{}, invalidParams("relative 与 startTime/endTime 不能同时使用")
		}
		if _, ok := parseRelative(relative); !ok {
			return loghub.SearchRequest{}, invalidParams("relative 格式不正确，仅支持 15m、1h、1d 这类 <数字><s|m|h|d>")
		}
		normalized := strings.ReplaceAll(strings.ReplaceAll(relative, " ", ""), "\t", "")
		timeRange.Relative = &normalized
	} else {
		start, end, _, rangeErr := resolveRange("", request.StartTime, request.EndTime, now, time.Hour)
		if rangeErr != nil {
			return loghub.SearchRequest{}, rangeErr
		}
		timeRange.Start = &start
		timeRange.End = &end
	}

	body := loghub.SearchRequest{
		TimeRange: timeRange,
		Filters:   []any{},
		Limit:     limit,
		Sort:      loghub.Sort{Field: "timestamp", Direction: direction},
	}
	if service != "" {
		body.Service = &service
	}
	if queryText != "" {
		body.QueryText = &queryText
	}
	if datasource := strings.TrimSpace(request.Datasource); datasource != "" {
		body.Datasource = &datasource
	}
	return body, nil
}

// buildMetadataQuery 处理服务/字段查询的筛选条件；relative 会换算为 start/end。
func buildMetadataQuery(request Request) (loghub.MetadataQuery, *Error) {
	start, end, hasTime, err := resolveRange(request.Relative, request.StartTime, request.EndTime, time.Now(), 0)
	if err != nil {
		return loghub.MetadataQuery{}, err
	}
	query := loghub.MetadataQuery{
		Datasource: strings.TrimSpace(request.Datasource),
		Service:    strings.TrimSpace(request.Service),
		Keyword:    strings.TrimSpace(request.Keyword),
	}
	if hasTime {
		query.Start = start
		query.End = end
	}
	return query, nil
}

// buildContextRequest 校验并生成单条日志上下文请求。
func buildContextRequest(request Request) (loghub.ContextRequest, *Error) {
	timestamp, ok, err := parseTimestamp(request.Timestamp)
	if err != nil {
		return loghub.ContextRequest{}, invalidParams("timestamp 无效：" + err.Error())
	}
	if !ok {
		return loghub.ContextRequest{}, invalidParams("timestamp 不能为空")
	}
	before := request.Before
	if before == 0 {
		before = 10
	}
	if before < 0 || before > 100 {
		return loghub.ContextRequest{}, invalidParams("before 取值范围为 0-100")
	}
	after := request.After
	if after == 0 {
		after = 10
	}
	if after < 0 || after > 100 {
		return loghub.ContextRequest{}, invalidParams("after 取值范围为 0-100")
	}
	labels := request.Labels
	if labels == nil {
		labels = map[string]any{}
	}
	body := loghub.ContextRequest{
		Timestamp: timestamp,
		Labels:    labels,
		Stream:    strings.TrimSpace(request.Stream),
		Before:    before,
		After:     after,
	}
	if datasource := strings.TrimSpace(request.Datasource); datasource != "" {
		body.Datasource = &datasource
	}
	return body, nil
}

// ---------- traces 参数校验 ----------

// validateTraceID 校验 trace ID，只允许 16-64 位十六进制，避免把任意字符串拼进 URL。
func validateTraceID(value string) (string, *Error) {
	traceID := strings.TrimSpace(value)
	if traceID == "" {
		return "", invalidParams("traceId 不能为空")
	}
	if !traceIDPattern.MatchString(traceID) {
		return "", invalidParams("traceId 格式不正确：应为 16-64 位十六进制")
	}
	return traceID, nil
}

// buildTraceRange 处理 traces 工具的 relative 与显式时间；defaultWindow 为 0 表示不限制时间。
func buildTraceRange(request Request, now time.Time, defaultWindow time.Duration) (*string, *int64, *int64, *Error) {
	if relative := strings.TrimSpace(request.Relative); relative != "" {
		if hasTimeValue(request.StartTime) || hasTimeValue(request.EndTime) {
			return nil, nil, nil, invalidParams("relative 与 startTime/endTime 不能同时使用")
		}
		if _, ok := parseRelative(relative); !ok {
			return nil, nil, nil, invalidParams("relative 格式不正确，仅支持 15m、1h、1d 这类 <数字><s|m|h|d>")
		}
		normalized := strings.ReplaceAll(strings.ReplaceAll(relative, " ", ""), "\t", "")
		return &normalized, nil, nil, nil
	}
	start, end, hasTime, rangeErr := resolveRange("", request.StartTime, request.EndTime, now, defaultWindow)
	if rangeErr != nil {
		return nil, nil, nil, rangeErr
	}
	if !hasTime {
		return nil, nil, nil, nil
	}
	return nil, &start, &end, nil
}

// buildTraceSearchQuery 校验 GET /traces 参数；未给时间默认最近 1 小时。
func buildTraceSearchQuery(request Request, now time.Time) (loghub.TraceSearchQuery, *Error) {
	datasource := strings.TrimSpace(request.Datasource)
	if datasource == "" {
		return loghub.TraceSearchQuery{}, invalidParams("datasource 不能为空：请先调用 list_datasources 选择 traces 数据源")
	}
	limit := request.Limit
	if limit == 0 {
		limit = 20
	}
	if _, ok := traceLimits[limit]; !ok {
		return loghub.TraceSearchQuery{}, invalidParams("limit 仅支持 20、50、100")
	}
	relative, start, end, rangeErr := buildTraceRange(request, now, time.Hour)
	if rangeErr != nil {
		return loghub.TraceSearchQuery{}, rangeErr
	}
	return loghub.TraceSearchQuery{
		Datasource:  datasource,
		Service:     strings.TrimSpace(request.Service),
		Operation:   strings.TrimSpace(request.Operation),
		MinDuration: strings.TrimSpace(request.MinDuration),
		Relative:    relative,
		Start:       start,
		End:         end,
		Limit:       limit,
	}, nil
}

// buildTraceServicesQuery 校验 GET /traces/services 参数；未给时间时不限制。
func buildTraceServicesQuery(request Request, now time.Time) (loghub.TraceServicesQuery, *Error) {
	datasource := strings.TrimSpace(request.Datasource)
	if datasource == "" {
		return loghub.TraceServicesQuery{}, invalidParams("datasource 不能为空：请先调用 list_datasources 选择 traces 数据源")
	}
	relative, start, end, rangeErr := buildTraceRange(request, now, 0)
	if rangeErr != nil {
		return loghub.TraceServicesQuery{}, rangeErr
	}
	return loghub.TraceServicesQuery{
		Datasource: datasource,
		Relative:   relative,
		Start:      start,
		End:        end,
	}, nil
}

// buildTraceLogsRequest 校验 POST /traces/{traceId}/logs 参数。
func buildTraceLogsRequest(request Request) (string, loghub.TraceLogsRequest, *Error) {
	traceID, idErr := validateTraceID(request.TraceID)
	if idErr != nil {
		return "", loghub.TraceLogsRequest{}, idErr
	}
	traceDatasource := strings.TrimSpace(request.TraceDatasource)
	if traceDatasource == "" {
		return "", loghub.TraceLogsRequest{}, invalidParams("traceDatasource 不能为空：请传入 traces 数据源（如 prod-tempo）")
	}
	limit := request.Limit
	if limit == 0 {
		limit = 100
	}
	if limit < 1 || limit > 1000 {
		return "", loghub.TraceLogsRequest{}, invalidParams("limit 取值范围为 1-1000")
	}
	body := loghub.TraceLogsRequest{
		TraceDatasource: traceDatasource,
		Limit:           limit,
	}
	if logsDatasource := strings.TrimSpace(request.LogsDatasource); logsDatasource != "" {
		body.LogsDatasource = &logsDatasource
	}
	return traceID, body, nil
}

// resolveRange 统一处理 relative 与显式 start/end。has 为 false 表示不限制时间。
func resolveRange(relative string, startValue, endValue any, now time.Time, defaultWindow time.Duration) (int64, int64, bool, *Error) {
	if relative = strings.TrimSpace(relative); relative != "" {
		if hasTimeValue(startValue) || hasTimeValue(endValue) {
			return 0, 0, false, invalidParams("relative 与 startTime/endTime 不能同时使用")
		}
		duration, ok := parseRelative(relative)
		if !ok {
			return 0, 0, false, invalidParams("relative 格式不正确，仅支持 15m、1h、1d 这类 <数字><s|m|h|d>")
		}
		return now.Add(-duration).UnixMilli(), now.UnixMilli(), true, nil
	}

	hasStart := hasTimeValue(startValue)
	hasEnd := hasTimeValue(endValue)
	if hasStart != hasEnd {
		return 0, 0, false, invalidParams("startTime 与 endTime 必须同时提供")
	}
	if !hasStart {
		if defaultWindow <= 0 {
			return 0, 0, false, nil
		}
		return now.Add(-defaultWindow).UnixMilli(), now.UnixMilli(), true, nil
	}

	start, _, err := parseTimestamp(startValue)
	if err != nil {
		return 0, 0, false, invalidParams("startTime 无效：" + err.Error())
	}
	end, _, err := parseTimestamp(endValue)
	if err != nil {
		return 0, 0, false, invalidParams("endTime 无效：" + err.Error())
	}
	if end <= start {
		return 0, 0, false, invalidParams("endTime 必须晚于 startTime")
	}
	return start, end, true, nil
}

func parseRelative(value string) (time.Duration, bool) {
	matches := relativePattern.FindStringSubmatch(strings.TrimSpace(value))
	if matches == nil {
		return 0, false
	}
	count, err := strconv.Atoi(matches[1])
	if err != nil || count <= 0 {
		return 0, false
	}
	unit := map[string]time.Duration{
		"s": time.Second,
		"m": time.Minute,
		"h": time.Hour,
		"d": 24 * time.Hour,
	}[matches[2]]
	return time.Duration(count) * unit, unit != 0
}

func hasTimeValue(value any) bool {
	switch typed := value.(type) {
	case nil:
		return false
	case string:
		return strings.TrimSpace(typed) != ""
	case json.Number:
		return typed.String() != ""
	case float64:
		return typed != 0
	case int:
		return typed != 0
	case int64:
		return typed != 0
	}
	return true
}

// parseTimestamp 支持 RFC3339、10 位秒与 13 位毫秒。
func parseTimestamp(value any) (int64, bool, error) {
	if value == nil {
		return 0, false, nil
	}
	switch typed := value.(type) {
	case string:
		text := strings.TrimSpace(typed)
		if text == "" {
			return 0, false, nil
		}
		for _, layout := range []string{time.RFC3339Nano, time.RFC3339, "2006-01-02 15:04:05"} {
			if parsed, err := time.Parse(layout, text); err == nil {
				return parsed.UnixMilli(), true, nil
			}
		}
		return parseEpochString(text)
	case json.Number:
		return parseEpochString(typed.String())
	case float64:
		return epochToMillis(int64(typed))
	case int:
		return epochToMillis(int64(typed))
	case int64:
		return epochToMillis(typed)
	default:
		return 0, false, fmt.Errorf("不支持的类型 %T", value)
	}
}

func parseEpochString(text string) (int64, bool, error) {
	number, err := strconv.ParseInt(text, 10, 64)
	if err != nil {
		return 0, false, fmt.Errorf("需要 RFC3339 或 epoch 时间")
	}
	return epochToMillis(number)
}

// epochToMillis 把 10 位以内的数值视为秒，其余视为毫秒。
func epochToMillis(value int64) (int64, bool, error) {
	if value <= 0 {
		return 0, false, fmt.Errorf("时间必须大于 0")
	}
	if value < 1_000_000_000_000 {
		return value * 1000, true, nil
	}
	return value, true, nil
}

// ---------- schema helpers ----------

func mcpSchema(properties map[string]any, required ...string) map[string]any {
	props := map[string]any{
		"connectionId": mcpStringProp("DBX 连接 ID，由宿主自动注入；调用方无需填写。"),
	}
	for key, value := range properties {
		props[key] = value
	}
	schema := map[string]any{"type": "object", "properties": props}
	if len(required) > 0 {
		schema["required"] = required
	}
	return schema
}

func mcpStringProp(description string) map[string]any {
	return map[string]any{"type": "string", "description": description}
}

func mcpTimeProp(description string) map[string]any {
	return map[string]any{
		"description": description,
		"anyOf": []map[string]any{
			{"type": "string"},
			{"type": "number"},
		},
	}
}

func mcpIntProp(description string, minimum, maximum int) map[string]any {
	return map[string]any{
		"type":        "integer",
		"description": description,
		"minimum":     minimum,
		"maximum":     maximum,
	}
}

func mcpEnumIntProp(description string, values []int) map[string]any {
	items := make([]any, 0, len(values))
	for _, value := range values {
		items = append(items, value)
	}
	return map[string]any{
		"type":        "integer",
		"description": description,
		"enum":        items,
	}
}

func mcpEnumStringProp(description string, values []string) map[string]any {
	items := make([]any, 0, len(values))
	for _, value := range values {
		items = append(items, value)
	}
	return map[string]any{
		"type":        "string",
		"description": description,
		"enum":        items,
	}
}

func mcpObjectProp(description string) map[string]any {
	return map[string]any{"type": "object", "description": description, "additionalProperties": true}
}
