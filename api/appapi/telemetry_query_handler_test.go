package appapi

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/matryer/is"
	"github.com/stefanmcshane/borq/business/server/apps"
	"github.com/stefanmcshane/borq/foundations/sqlite"
)

// TestTelemetryQueryHttp owns request validation and the native store protocol,
// including instant totals, range streams, time bounds and error redaction.
func TestTelemetryQueryHttp(t *testing.T) {
	assert := is.New(t)
	queries := make(chan struct {
		path   string
		values url.Values
	}, 20)
	backend := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		queries <- struct {
			path   string
			values url.Values
		}{request.URL.Path, request.URL.Query()}
		if strings.Contains(request.URL.Query().Get("query"), "unavailable") {
			http.Error(writer, "private-store-diagnostic", http.StatusServiceUnavailable)
			return
		}
		if strings.Contains(request.URL.Query().Get("query"), "rejected") {
			http.Error(writer, "private-query-diagnostic", http.StatusUnprocessableEntity)
			return
		}
		if request.URL.Path == "/loki/api/v1/query_range" {
			_, _ = fmt.Fprint(writer, `{"status":"success","data":{"resultType":"streams","result":[{"stream":{"pod":"web-1"},"values":[["1790812800123456789","<script>untrusted</script>"]]}]}}`)
			return
		}
		if request.URL.Path == "/api/v1/query_range" {
			_, _ = fmt.Fprint(writer, `{"status":"success","data":{"resultType":"matrix","result":[{"metric":{"pod":"web-1"},"values":[[1790812800,"0.5"]]}]}}`)
			return
		}
		_, _ = fmt.Fprint(writer, `{"status":"success","data":{"resultType":"vector","result":[{"metric":{},"value":[1790812800,"1234567890123456789"]}]},"warnings":["partial fixture history"]}`)
	}))
	t.Cleanup(backend.Close)
	file := filepath.Join(t.TempDir(), "state.sqlite")
	database, err := sqlite.New(t.Context(), file)
	assert.NoErr(err)
	space, err := json.Marshal(map[string]any{"space": apps.Space{ID: "space-id", Organization: "team", Name: "dev", Cluster: "target", Namespace: "saved-namespace"}})
	assert.NoErr(err)
	assert.NoErr(database.Commit(t.Context(), []sqlite.Write{{Collection: "space", Key: "team/dev", Value: space}}))
	assert.NoErr(database.Close())
	manager, err := apps.NewManager(t.Context(), apps.NewInput{DatabasePath: file, LokiQueryUrl: backend.URL, PrometheusQueryUrl: backend.URL})
	assert.NoErr(err)
	t.Cleanup(func() { assert.NoErr(manager.Close()) })
	api, err := NewHandler(manager)
	assert.NoErr(err)
	call := func(kind, body string) *httptest.ResponseRecorder {
		response := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodPost, "/api/v1/organizations/team/spaces/dev/"+kind+"/query", strings.NewReader(body))
		request.Header.Set("Content-Type", "application/json")
		api.ServeHTTP(response, request)
		return response
	}
	for _, test := range []struct{ kind, body, path, resultType string }{
		{"logs", `{"query":"sum(count_over_time({borq_app=\"web\"} | json | msg=\"syllabus.print\" | __error__=\"\" [168h]))","instant":true,"end":"2026-10-01T17:30:00+05:30"}`, "/loki/api/v1/query", "vector"},
		{"logs", `{"query":"{} | json","start":"2026-09-24T12:00:00Z","end":"2026-10-01T12:00:00Z","limit":1000}`, "/loki/api/v1/query_range", "streams"},
		{"metrics", `{"query":"sum(rate(container_cpu_usage_seconds_total[5m]))","instant":true,"end":"2026-10-01T12:00:00Z"}`, "/api/v1/query", "vector"},
		{"metrics", `{"query":"container_memory_working_set_bytes","start":"2026-09-24T17:30:00+05:30","end":"2026-10-01T17:30:00+05:30","stepSeconds":300}`, "/api/v1/query_range", "matrix"},
	} {
		t.Run(test.path, func(t *testing.T) {
			assert := is.New(t)
			response := call(test.kind, test.body)
			if response.Code != http.StatusOK {
				t.Fatalf("query failed: %d %s", response.Code, response.Body.String())
			}
			assert.Equal(response.Header().Get("Cache-Control"), "no-store")
			var result TelemetryQueryResult
			assert.NoErr(json.Unmarshal(response.Body.Bytes(), &result))
			assert.Equal(string(result.ResultType), test.resultType)
			query := <-queries
			assert.Equal(query.path, test.path)
			if test.resultType == "vector" {
				assert.Equal(query.values.Get("time"), "2026-10-01T12:00:00Z")
				assert.Equal(query.values.Get("start"), "")
				assert.True(strings.Contains(response.Body.String(), `"1234567890123456789"`))
				assert.True(result.Warnings != nil && len(*result.Warnings) == 1)
			} else {
				start, err := time.Parse(time.RFC3339, query.values.Get("start"))
				assert.NoErr(err)
				end, err := time.Parse(time.RFC3339, query.values.Get("end"))
				assert.NoErr(err)
				assert.Equal(start.Location(), time.UTC)
				assert.Equal(end.Location(), time.UTC)
				assert.Equal(end.Sub(start), 168*time.Hour)
				assert.True(query.values.Get("step") != "")
			}
			if test.resultType == "streams" {
				assert.Equal(query.values.Get("limit"), "1000")
				assert.True(strings.Contains(response.Body.String(), "1790812800123456789"))
				assert.True(!strings.Contains(response.Body.String(), "<script>"))
			}
		})
	}
	for _, body := range []string{
		`{"query":""}`, `{"query":"sum("}`, `{"query":"up","limit":0}`, `{"query":"up","limit":1001}`,
		`{"query":"up","instant":true,"start":"2026-10-01T12:00:00Z"}`,
		`{"query":"up","instant":true,"stepSeconds":30}`,
		`{"query":"up","stepSeconds":0}`, `{"query":"up","stepSeconds":86401}`,
		`{"query":"up","start":"2026-08-01T12:00:00Z","end":"2026-10-01T12:00:00Z"}`,
		`{"query":"up","start":"2026-10-02T12:00:00Z","end":"2026-10-01T12:00:00Z"}`,
		`{"query":"up","start":"2026-09-24T12:00:00Z","end":"2026-10-01T12:00:00Z","stepSeconds":1}`,
		`{"query":"up","end":"2999-01-01T00:00:00Z"}`, `{"query":"up","namespace":"other"}`,
		`{"query":"` + strings.Repeat("x", 16385) + `"}`,
	} {
		response := call("metrics", body)
		assert.Equal(response.Code, http.StatusBadRequest)
		assert.Equal(len(queries), 0)
	}
	response := call("logs", `{"query":"{}","instant":true}`)
	assert.Equal(response.Code, http.StatusBadRequest)
	assert.Equal(len(queries), 0)
	response = call("metrics", `{"query":"rejected"}`)
	assert.Equal(response.Code, http.StatusBadRequest)
	assert.True(strings.Contains(response.Body.String(), "query rejected"))
	assert.True(!strings.Contains(response.Body.String(), "private-query-diagnostic"))
	<-queries
	for _, clock := range []struct {
		ahead  time.Duration
		status int
	}{
		{30 * time.Second, http.StatusOK}, {2 * time.Minute, http.StatusBadRequest},
	} {
		end := time.Now().Add(clock.ahead).UTC().Format(time.RFC3339Nano)
		response = call("metrics", `{"query":"up","instant":true,"end":"`+end+`"}`)
		assert.Equal(response.Code, clock.status)
		if clock.status == http.StatusOK {
			<-queries
		} else {
			assert.Equal(len(queries), 0)
		}
	}
	response = call("metrics", `{"query":"unavailable"}`)
	assert.Equal(response.Code, http.StatusServiceUnavailable)
	assert.Equal(response.Header().Get("Retry-After"), "15")
	assert.True(!strings.Contains(response.Body.String(), "private-store-diagnostic"))
	<-queries
}
