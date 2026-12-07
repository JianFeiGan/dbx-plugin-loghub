"""Drive the packaged OpsHub LogHub sidecar's MCP bridge over JSON Lines with a fake OpsHub server.

Checks:
  - mcp/tools lists four read-only tools;
  - access-token passthrough, refresh-on-401 and missing-token guidance;
  - connection/test validates the token through /api/v1/auth/me;
  - search request body matches the OpsHub frontend contract (time_range/service/query_text/
    filters/limit/sort/datasource), including relative and explicit time ranges;
  - limit, time-range and missing-argument validation;
  - list_services and get_log_context request shapes;
  - unknown tools are rejected without dispatching.

Usage:
  python3 scripts/probe-mcp.py --exe backend/bin/dbx-plugin-loghub
"""

import argparse
import json
import subprocess
import threading
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from urllib.parse import parse_qs, urlparse

REFRESH_CALLS = 0
SEARCH_BODIES = []
CONTEXT_BODY = {}
AUTH_HEADERS = []
TRACE_SEARCH_QUERY = {}
TRACE_SERVICES_QUERY = {}
TRACE_DETAIL_QUERY = {}
TRACE_DETAIL_PATH = ""
TRACE_LOGS_QUERY = {}
TRACE_LOGS_BODY = {}
TRACE_SEARCH_CALLS = 0

VALID_TOKENS = {"test-token", "fresh-token"}


class FakeOpsHub(BaseHTTPRequestHandler):
    def log_message(self, *args):  # silence
        pass

    def _send(self, payload, code=200):
        body = json.dumps(payload).encode()
        self.send_response(code)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def _authorized(self):
        token = (self.headers.get("Authorization") or "").removeprefix("Bearer ")
        AUTH_HEADERS.append(token)
        if token in VALID_TOKENS:
            return True
        self._send({"detail": "未登录或会话已失效"}, 401)
        return False

    def _query(self):
        return {key: values[0] for key, values in parse_qs(urlparse(self.path).query).items()}

    def do_GET(self):
        global TRACE_SEARCH_QUERY, TRACE_SERVICES_QUERY, TRACE_DETAIL_QUERY, TRACE_DETAIL_PATH, TRACE_SEARCH_CALLS
        path = self.path.split("?")[0]
        if path == "/api/v1/auth/me":
            token = (self.headers.get("Authorization") or "").removeprefix("Bearer ")
            AUTH_HEADERS.append(token)
            if token in VALID_TOKENS:
                self._send({"username": "tester", "name": "测试用户"})
            else:
                self._send({"detail": "Not authenticated"}, 403)
            return
        if not self._authorized():
            return
        if path == "/api/v1/loghub/logs/datasources":
            self._send({"items": [{"code": "ds-main", "name": "主数据源"}], "total": 1})
            return
        if path == "/api/v1/loghub/logs/datasources/active":
            self._send({"datasources": [{"code": "ds-main", "is_default": True}]})
            return
        if path == "/api/v1/loghub/logs/services":
            self._send({"services": [
                {"name": "svc-a", "namespace": None, "environments": []},
                {"name": "svc-b", "namespace": None, "environments": []},
            ]})
            return
        if path == "/api/v1/loghub/logs/fields":
            self._send({"fields": ["service", "level"]})
            return
        if path == "/api/v1/loghub/traces":
            TRACE_SEARCH_CALLS += 1
            TRACE_SEARCH_QUERY = self._query()
            self._send({
                "traces": [{
                    "trace_id": "0123456789abcdef",
                    "root_service": "svc-a",
                    "root_operation": "GET /api",
                    "start_time_ms": 1700000000000,
                    "duration_ms": 12,
                    "service_count": 2,
                    "span_count": 5,
                    "has_error": True,
                }],
                "total": 1,
                "limit": 50,
                "error": None,
            })
            return
        if path == "/api/v1/loghub/traces/services":
            TRACE_SERVICES_QUERY = self._query()
            self._send({"services": ["svc-a", "svc-b"], "error": None})
            return
        if path.startswith("/api/v1/loghub/traces/"):
            TRACE_DETAIL_PATH = path
            TRACE_DETAIL_QUERY = self._query()
            trace_id = path.rsplit("/", 1)[-1]
            self._send({
                "trace_id": trace_id,
                "start_time_ms": 1700000000000,
                "duration_ms": 12,
                "span_count": 1,
                "service_count": 1,
                "has_error": False,
                "services": [{"service": "svc-a"}],
                "spans": [{
                    "span_id": "span-1",
                    "parent_span_id": "",
                    "trace_id": trace_id,
                    "operation": "GET /api",
                    "service": "svc-a",
                    "kind": "server",
                    "start_time_ms": 1700000000000,
                    "duration_ms": 12,
                    "status": {"code": 0, "message": ""},
                    "tags": {"http.method": "GET"},
                    "service_tags": {"env": "prod"},
                }],
            })
            return
        self._send({"detail": "not found"}, 404)

    def do_POST(self):
        global REFRESH_CALLS, CONTEXT_BODY, TRACE_LOGS_QUERY, TRACE_LOGS_BODY
        length = int(self.headers.get("Content-Length", 0))
        raw = self.rfile.read(length).decode("utf-8", "replace")
        body = json.loads(raw) if raw else {}
        path = self.path.split("?")[0]

        if path == "/api/v1/auth/refresh":
            REFRESH_CALLS += 1
            self._send({"access_token": "fresh-token", "refresh_token": "refresh-token-2"})
            return
        if not self._authorized():
            return
        if path == "/api/v1/loghub/logs/search":
            SEARCH_BODIES.append(body)
            self._send({
                "items": [{
                    "timestamp": 1700000000000,
                    "service": "svc-a",
                    "level": "ERROR",
                    "message": "boom",
                    "labels": {"service": "svc-a"},
                    "stream": "stdout",
                }],
                "total": 42,
                "has_more": True,
                "next_cursor": "cursor-1",
            })
            return
        if path == "/api/v1/loghub/logs/context":
            CONTEXT_BODY = body
            self._send({
                "before": [{"message": "before"}],
                "after": [{"message": "target"}, {"message": "after"}],
            })
            return
        if path.startswith("/api/v1/loghub/traces/") and path.endswith("/logs"):
            TRACE_LOGS_QUERY = self._query()
            TRACE_LOGS_BODY = body
            trace_id = path.rsplit("/", 2)[-2]
            if body.get("trace_datasource") == "tempo-no-logs":
                self._send({
                    "trace_id": trace_id,
                    "logs": [],
                    "error": "Tempo 数据源未配置关联日志数据源",
                })
                return
            self._send({
                "trace_id": trace_id,
                "logs": [{"timestamp": 1700000000000, "message": "trace log"}],
                "error": None,
            })
            return
        self._send({"detail": "not found"}, 404)


def call(proc, message):
    proc.stdin.write(json.dumps(message) + "\n")
    proc.stdin.flush()
    line = proc.stdout.readline().strip()
    return json.loads(line) if line else {}


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--exe", required=True)
    args = parser.parse_args()

    server = ThreadingHTTPServer(("127.0.0.1", 0), FakeOpsHub)
    threading.Thread(target=server.serve_forever, daemon=True).start()
    port = server.server_address[1]
    base_url = f"http://127.0.0.1:{port}"

    proc = subprocess.Popen(
        [args.exe],
        stdin=subprocess.PIPE,
        stdout=subprocess.PIPE,
        stderr=subprocess.PIPE,
        text=True,
        encoding="utf-8",
        errors="replace",
    )

    def lifecycle(connection_id, **extra):
        connection = {
            "id": connection_id,
            "name": "OpsHub",
            "external_config": {"base_url": base_url},
        }
        connection.update(extra)
        return {"connection": connection, "runtime": {"host": "127.0.0.1", "port": port}}

    access_lifecycle = lifecycle("conn-access", access_token="test-token")
    invalid_lifecycle = lifecycle("conn-invalid", access_token="bad-token")
    refresh_lifecycle = lifecycle(
        "conn-refresh", access_token="expired-token", refresh_token="refresh-token"
    )

    checks = []
    request_id = [0]

    def rpc(method, params):
        request_id[0] += 1
        return call(proc, {"jsonrpc": "2.0", "id": request_id[0], "method": method, "params": params})

    def mcp_call(tool, arguments, life):
        return rpc("mcp/call", {"tool": tool, "arguments": arguments, "lifecycle": life})

    def text_of(response):
        return response.get("result", {}).get("content", [{}])[0].get("text", "")

    def is_error(response):
        return response.get("result", {}).get("isError") is True

    try:
        init = rpc("plugin/initialize", {"host": {"protocolVersions": [1]}})
        checks.append(("initialize", "result" in init))

        connection_test = rpc("connection/test", access_lifecycle)
        result = connection_test.get("result", {})
        checks.append(
            (
                "connection/test succeeds with access token",
                result.get("success") is True
                and (result.get("user") or {}).get("username") == "tester"
                and result.get("baseURL", "").endswith("/api/v1/loghub"),
            )
        )

        refresh_test = rpc("connection/test", refresh_lifecycle)
        refresh_result = refresh_test.get("result", {})
        checks.append(
            (
                "connection/test refreshes on 403",
                refresh_result.get("success") is True
                and (refresh_result.get("user") or {}).get("username") == "tester"
                and REFRESH_CALLS >= 1,
            )
        )

        connect = rpc("connection/connect", access_lifecycle)
        checks.append(("connection/connect succeeds", connect.get("result", {}).get("success") is True))

        tools = rpc("mcp/tools", {})
        tool_list = tools.get("result", {}).get("tools", [])
        names = {tool.get("name") for tool in tool_list}
        annotations = {tool.get("name"): tool.get("annotations", {}) for tool in tool_list}
        write_names = {name for name, ann in annotations.items() if ann.get("readOnlyHint") is not True}
        checks.append(("8 tools listed", len(tool_list) == 8))
        checks.append(
            (
                "all expected tools present",
                {
                    "list_datasources", "list_services", "search_logs", "get_log_context",
                    "list_trace_services", "search_traces", "get_trace", "get_trace_logs",
                } <= names,
            )
        )
        checks.append(("all tools read-only", write_names == set()))
        checks.append(
            (
                "all tools declare connectionId",
                all("connectionId" in tool.get("inputSchema", {}).get("properties", {}) for tool in tool_list),
            )
        )

        datasources = mcp_call("list_datasources", {}, access_lifecycle)
        checks.append(("list_datasources reaches OpsHub", "ds-main" in text_of(datasources)))
        checks.append(("access token is passed through", "test-token" in AUTH_HEADERS))

        services = mcp_call(
            "list_services",
            {"datasource": "ds-main", "relative": "15m"},
            access_lifecycle,
        )
        checks.append(
            (
                "list_services returns services",
                not is_error(services) and "svc-a" in text_of(services),
            )
        )

        before = len(SEARCH_BODIES)
        search = mcp_call(
            "search_logs",
            {
                "service": "svc-a",
                "queryText": "error",
                "relative": "1h",
                "datasource": "ds-main",
                "limit": 500,
                "sortDirection": "asc",
            },
            access_lifecycle,
        )
        checks.append(
            (
                "search_logs returns items, total and has_more",
                not is_error(search)
                and '"has_more":true' in text_of(search)
                and '"total":42' in text_of(search)
                and '"next_cursor":"cursor-1"' in text_of(search)
                and "boom" in text_of(search),
            )
        )
        checks.append(("search_logs reaches OpsHub once", len(SEARCH_BODIES) == before + 1))
        body = SEARCH_BODIES[-1]
        time_range = body.get("time_range", {})
        checks.append(
            (
                "search body uses relative range",
                time_range.get("relative") == "1h"
                and time_range.get("start") is None
                and time_range.get("end") is None
                and "preset" not in time_range,
            )
        )
        checks.append(
            (
                "search body carries filters and sort",
                body.get("service") == "svc-a"
                and body.get("query_text") == "error"
                and body.get("datasource") == "ds-main"
                and body.get("limit") == 500
                and body.get("filters") == []
                and body.get("sort") == {"field": "timestamp", "direction": "asc"},
            )
        )

        explicit = mcp_call(
            "search_logs",
            {
                "service": "svc-a",
                "startTime": 1700000000000,
                "endTime": 1700003600000,
            },
            access_lifecycle,
        )
        checks.append(("explicit time range accepted", not is_error(explicit)))
        explicit_range = SEARCH_BODIES[-1].get("time_range", {})
        checks.append(
            (
                "explicit time range serialized",
                explicit_range.get("relative") is None
                and explicit_range.get("start") == 1700000000000
                and explicit_range.get("end") == 1700003600000
                and "preset" not in explicit_range,
            )
        )

        default_range = mcp_call("search_logs", {"service": "svc-a"}, access_lifecycle)
        checks.append(("default time range accepted", not is_error(default_range)))
        default_body = SEARCH_BODIES[-1].get("time_range", {})
        checks.append(
            (
                "default range is one hour",
                default_body.get("relative") is None
                and isinstance(default_body.get("start"), int)
                and isinstance(default_body.get("end"), int)
                and default_body["end"] - default_body["start"] == 3600000,
            )
        )

        before = len(SEARCH_BODIES)
        bad_limit = mcp_call(
            "search_logs",
            {"service": "svc-a", "limit": 50},
            access_lifecycle,
        )
        checks.append(("invalid limit rejected", is_error(bad_limit)))
        missing_filter = mcp_call("search_logs", {"limit": 100}, access_lifecycle)
        checks.append(("missing service rejected", is_error(missing_filter)))
        query_only = mcp_call("search_logs", {"queryText": "error"}, access_lifecycle)
        checks.append(
            (
                "query text without service rejected",
                is_error(query_only) and "按服务查询" in text_of(query_only),
            )
        )
        one_sided = mcp_call(
            "search_logs",
            {"service": "svc-a", "startTime": 1700000000000},
            access_lifecycle,
        )
        checks.append(("one-sided time range rejected", is_error(one_sided)))
        reversed_range = mcp_call(
            "search_logs",
            {"service": "svc-a", "startTime": 1700003600000, "endTime": 1700000000000},
            access_lifecycle,
        )
        checks.append(("reversed time range rejected", is_error(reversed_range)))
        mixed_range = mcp_call(
            "search_logs",
            {"service": "svc-a", "relative": "1h", "startTime": 1700000000000, "endTime": 1700003600000},
            access_lifecycle,
        )
        checks.append(("relative with explicit range rejected", is_error(mixed_range)))
        checks.append(("invalid requests never reach OpsHub", len(SEARCH_BODIES) == before))

        context = mcp_call(
            "get_log_context",
            {
                "timestamp": 1700000000000,
                "labels": {"service": "svc-a"},
                "stream": "stdout",
                "datasource": "ds-main",
                "before": 3,
                "after": 4,
            },
            access_lifecycle,
        )
        checks.append(("get_log_context succeeds", not is_error(context) and "target" in text_of(context)))
        checks.append(
            (
                "context body matches OpsHub contract",
                CONTEXT_BODY.get("timestamp") == 1700000000000
                and CONTEXT_BODY.get("labels") == {"service": "svc-a"}
                and CONTEXT_BODY.get("stream") == "stdout"
                and CONTEXT_BODY.get("before") == 3
                and CONTEXT_BODY.get("after") == 4
                and CONTEXT_BODY.get("datasource") == "ds-main",
            )
        )

        missing_timestamp = mcp_call("get_log_context", {"stream": "stdout"}, access_lifecycle)
        checks.append(("missing context timestamp rejected", is_error(missing_timestamp)))

        trace_services = mcp_call(
            "list_trace_services",
            {"datasource": "prod-tempo", "relative": "15m"},
            access_lifecycle,
        )
        checks.append(
            (
                "list_trace_services returns services",
                not is_error(trace_services) and "svc-a" in text_of(trace_services),
            )
        )
        checks.append(
            (
                "trace services query carries datasource/relative",
                TRACE_SERVICES_QUERY.get("datasource") == "prod-tempo"
                and TRACE_SERVICES_QUERY.get("relative") == "15m",
            )
        )

        trace_search = mcp_call(
            "search_traces",
            {
                "datasource": "prod-tempo",
                "service": "svc-a",
                "operation": "GET /api",
                "minDuration": "100ms",
                "relative": "1h",
                "limit": 50,
            },
            access_lifecycle,
        )
        trace_text = text_of(trace_search)
        checks.append(
            (
                "search_traces returns traces and total",
                not is_error(trace_search)
                and '"total":1' in trace_text
                and "0123456789abcdef" in trace_text,
            )
        )
        checks.append(
            (
                "trace search query uses relative and filters",
                TRACE_SEARCH_QUERY.get("datasource") == "prod-tempo"
                and TRACE_SEARCH_QUERY.get("service") == "svc-a"
                and TRACE_SEARCH_QUERY.get("operation") == "GET /api"
                and TRACE_SEARCH_QUERY.get("min_duration") == "100ms"
                and TRACE_SEARCH_QUERY.get("relative") == "1h"
                and TRACE_SEARCH_QUERY.get("limit") == "50"
                and "start" not in TRACE_SEARCH_QUERY
                and "end" not in TRACE_SEARCH_QUERY,
            )
        )

        trace_explicit = mcp_call(
            "search_traces",
            {
                "datasource": "prod-tempo",
                "startTime": 1700000000000,
                "endTime": 1700003600000,
            },
            access_lifecycle,
        )
        checks.append(("trace explicit range accepted", not is_error(trace_explicit)))
        checks.append(
            (
                "trace explicit query serialized",
                TRACE_SEARCH_QUERY.get("start") == "1700000000000"
                and TRACE_SEARCH_QUERY.get("end") == "1700003600000"
                and "relative" not in TRACE_SEARCH_QUERY,
            )
        )

        trace_default = mcp_call(
            "search_traces",
            {"datasource": "prod-tempo"},
            access_lifecycle,
        )
        checks.append(("trace default range accepted", not is_error(trace_default)))
        checks.append(
            (
                "trace default range is one hour",
                TRACE_SEARCH_QUERY.get("limit") == "20"
                and "relative" not in TRACE_SEARCH_QUERY
                and int(TRACE_SEARCH_QUERY.get("end", "0")) - int(TRACE_SEARCH_QUERY.get("start", "0")) == 3600000,
            )
        )

        before_trace_search = TRACE_SEARCH_CALLS
        bad_trace_limit = mcp_call(
            "search_traces",
            {"datasource": "prod-tempo", "limit": 10},
            access_lifecycle,
        )
        checks.append(("trace invalid limit rejected", is_error(bad_trace_limit)))
        missing_trace_datasource = mcp_call("search_traces", {"service": "svc-a"}, access_lifecycle)
        checks.append(("trace missing datasource rejected", is_error(missing_trace_datasource)))
        mixed_trace_range = mcp_call(
            "search_traces",
            {
                "datasource": "prod-tempo",
                "relative": "1h",
                "startTime": 1700000000000,
                "endTime": 1700003600000,
            },
            access_lifecycle,
        )
        checks.append(("trace relative with explicit rejected", is_error(mixed_trace_range)))
        checks.append(("invalid trace searches never reach OpsHub", TRACE_SEARCH_CALLS == before_trace_search))

        trace_id = "0123456789abcdef0123456789abcdef"
        trace_detail = mcp_call(
            "get_trace",
            {"traceId": trace_id, "datasource": "prod-tempo"},
            access_lifecycle,
        )
        detail_text = text_of(trace_detail)
        checks.append(
            (
                "get_trace returns spans and tags",
                not is_error(trace_detail) and "GET /api" in detail_text and "http.method" in detail_text,
            )
        )
        checks.append(
            (
                "get_trace path and datasource",
                TRACE_DETAIL_PATH == f"/api/v1/loghub/traces/{trace_id}"
                and TRACE_DETAIL_QUERY.get("datasource") == "prod-tempo",
            )
        )
        bad_trace_id = mcp_call(
            "get_trace",
            {"traceId": "not-a-trace", "datasource": "prod-tempo"},
            access_lifecycle,
        )
        checks.append(("invalid traceId rejected", is_error(bad_trace_id)))

        trace_logs = mcp_call(
            "get_trace_logs",
            {
                "traceId": trace_id,
                "traceDatasource": "prod-tempo",
                "logsDatasource": "prod-loki",
                "limit": 100,
            },
            access_lifecycle,
        )
        checks.append(
            (
                "get_trace_logs returns logs",
                not is_error(trace_logs) and "trace log" in text_of(trace_logs),
            )
        )
        checks.append(
            (
                "trace logs body matches contract",
                TRACE_LOGS_BODY.get("trace_datasource") == "prod-tempo"
                and TRACE_LOGS_BODY.get("logs_datasource") == "prod-loki"
                and TRACE_LOGS_BODY.get("limit") == 100,
            )
        )
        missing_trace_logs_datasource = mcp_call(
            "get_trace_logs",
            {"traceId": trace_id},
            access_lifecycle,
        )
        checks.append(("trace logs missing traceDatasource rejected", is_error(missing_trace_logs_datasource)))
        bad_trace_logs_limit = mcp_call(
            "get_trace_logs",
            {"traceId": trace_id, "traceDatasource": "prod-tempo", "limit": 1001},
            access_lifecycle,
        )
        checks.append(("trace logs invalid limit rejected", is_error(bad_trace_logs_limit)))
        bad_trace_logs_id = mcp_call(
            "get_trace_logs",
            {"traceId": "bad", "traceDatasource": "prod-tempo"},
            access_lifecycle,
        )
        checks.append(("trace logs invalid traceId rejected", is_error(bad_trace_logs_id)))
        tempo_error = mcp_call(
            "get_trace_logs",
            {"traceId": trace_id, "traceDatasource": "tempo-no-logs"},
            access_lifecycle,
        )
        checks.append(
            (
                "tempo error field passed through",
                not is_error(tempo_error) and "未配置关联日志" in text_of(tempo_error),
            )
        )

        unknown = mcp_call("delete_everything", {}, access_lifecycle)
        checks.append(("unknown tool rejected", is_error(unknown)))

        invalid = mcp_call("list_datasources", {}, invalid_lifecycle)
        checks.append(("invalid token without refresh is rejected", is_error(invalid)))
        checks.append(("error asks for opshub_access_token", "opshub_access_token" in text_of(invalid)))

        refresh_result = mcp_call(
            "search_logs",
            {"service": "svc-a", "relative": "15m"},
            refresh_lifecycle,
        )
        checks.append(("refresh-on-401 works", not is_error(refresh_result) and REFRESH_CALLS >= 1))
        checks.append(("refreshed token used for retry", "fresh-token" in AUTH_HEADERS))
    finally:
        proc.terminate()

    width = max(len(name) for name, _ in checks)
    for name, ok in checks:
        print(f"{'PASS' if ok else 'FAIL'} {name.ljust(width)}")
    if not all(ok for _, ok in checks):
        raise SystemExit(1)
    print("PROBE PASS")


if __name__ == "__main__":
    main()
