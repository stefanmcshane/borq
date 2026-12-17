package cli

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/matryer/is"
	"github.com/stefanmcshane/borq/api/appapi"
)

// TestTelemetryQueryCli owns profile selection, instant/range flags, JSON output
// and failed command exit behavior without duplicating query policy tests.
func TestTelemetryQueryCli(t *testing.T) {
	assert := is.New(t)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	var bodies []appapi.TelemetryQuery
	var paths []string
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		assert.Equal(request.Method, http.MethodPost)
		var body appapi.TelemetryQuery
		assert.NoErr(json.NewDecoder(request.Body).Decode(&body))
		bodies = append(bodies, body)
		paths = append(paths, request.URL.Path)
		writer.Header().Set("Content-Type", "application/json")
		if body.Query == "bad" {
			writer.WriteHeader(http.StatusBadRequest)
			_, _ = writer.Write([]byte(`{"message":"invalid expression"}`))
			return
		}
		_, _ = writer.Write([]byte(`{"resultType":"vector","result":[{"metric":{},"value":[1790812800,"42"]}]}`))
	}))
	t.Cleanup(server.Close)
	_, _, err := runConfiguredApplicationCommand("config", "set", "--profile", "telemetry", "--api-url", server.URL, "--organization", "team", "--space", "dev")
	assert.NoErr(err)
	output, _, err := runConfiguredApplicationCommand("logs", "query", `sum(count_over_time({borq_app="web"}[168h]))`, "--instant", "--end", "2026-10-01T17:30:00+05:30", "--profile", "telemetry")
	assert.NoErr(err)
	var result appapi.TelemetryQueryResult
	assert.NoErr(json.Unmarshal([]byte(output), &result))
	assert.Equal(string(result.ResultType), "vector")
	assert.True(strings.Contains(output, `"42"`))
	assert.True(bodies[0].Instant != nil && *bodies[0].Instant)
	assert.True(bodies[0].Start == nil && bodies[0].StepSeconds == nil)
	assert.Equal(bodies[0].End.Format(time.RFC3339), "2026-10-01T12:00:00Z")
	_, _, err = runConfiguredApplicationCommand("metrics", "query", "up", "--since", "168h", "--step", "5m", "--organization", "other", "--space", "preview", "--profile", "telemetry")
	assert.NoErr(err)
	assert.Equal(bodies[1].End.Sub(*bodies[1].Start), 168*time.Hour)
	assert.Equal(*bodies[1].StepSeconds, 300)
	assert.Equal(paths, []string{"/api/v1/organizations/team/spaces/dev/logs/query", "/api/v1/organizations/other/spaces/preview/metrics/query"})
	for _, flags := range [][]string{{"--instant", "--since", "1h"}, {"--instant", "--step", "30s"}, {"--limit", "0"}, {"--step", "500ms"}, {"--since", "800h"}, {"--end", "invalid"}} {
		_, _, err = runConfiguredApplicationCommand(append([]string{"logs", "query", "up", "--profile", "telemetry"}, flags...)...)
		assert.True(err != nil)
	}
	assert.Equal(len(paths), 2)
	_, _, err = runConfiguredApplicationCommand("metrics", "query", "bad", "--profile", "telemetry")
	assert.True(err != nil && strings.Contains(err.Error(), "invalid expression"))
}
