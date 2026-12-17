package webui

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/matryer/is"
	"github.com/stefanmcshane/borq/api/appapi"
	"github.com/stefanmcshane/borq/business/server/apps"
)

// TestTelemetryQueryUi owns UI-to-API forwarding of browser identity and native
// query results, including permission failures and cross-origin protection.
func TestTelemetryQueryUi(t *testing.T) {
	assert := is.New(t)
	var paths []string
	api := http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		paths = append(paths, request.URL.Path)
		principal, ok := apps.PrincipalFromContext(request.Context())
		assert.True(ok && principal.Admin)
		writer.Header().Set("Content-Type", "application/json")
		if strings.Contains(request.URL.Path, "/forbidden/") {
			writer.WriteHeader(http.StatusForbidden)
			_, _ = writer.Write([]byte(`{"message":"permission denied"}`))
			return
		}
		var query appapi.TelemetryQuery
		assert.NoErr(json.NewDecoder(request.Body).Decode(&query))
		assert.Equal(query.Query, "vector(42)")
		assert.True(query.Instant != nil && *query.Instant)
		assert.Equal(query.End.Format(time.RFC3339), "2026-10-01T12:00:00Z")
		_, _ = writer.Write([]byte(`{"resultType":"vector","result":[{"metric":{},"value":[1790812800,"42"]}]}`))
	})
	web, err := NewHandler(api)
	assert.NoErr(err)
	for _, test := range []struct {
		kind, space string
		crossOrigin bool
		status      int
	}{
		{"logs", "dev", false, http.StatusOK}, {"metrics", "dev", false, http.StatusOK},
		{"metrics", "forbidden", false, http.StatusForbidden}, {"other", "dev", false, http.StatusBadRequest},
		{"logs", "dev", true, http.StatusForbidden},
	} {
		body := `{"organization":"team","space":"` + test.space + `","kind":"` + test.kind + `","query":{"query":"vector(42)","instant":true,"end":"2026-10-01T17:30:00+05:30"}}`
		request := httptest.NewRequest(http.MethodPost, "http://borq.test/api/ui/telemetry-query", strings.NewReader(body))
		request.Header.Set("Content-Type", "application/json")
		if test.crossOrigin {
			request.Header.Set("Sec-Fetch-Site", "cross-site")
		}
		request = request.WithContext(apps.WithPrincipal(request.Context(), apps.Principal{Admin: true}))
		response := httptest.NewRecorder()
		web.ServeHTTP(response, request)
		assert.Equal(response.Code, test.status)
		if test.status == http.StatusOK {
			assert.Equal(response.Header().Get("Cache-Control"), "no-store")
			assert.True(strings.Contains(response.Body.String(), `"component":"telemetry-query"`))
			assert.True(strings.Contains(response.Body.String(), `"42"`))
		}
	}
	assert.Equal(len(paths), 3)
	assert.Equal(paths[0], "/api/v1/organizations/team/spaces/dev/logs/query")
	assert.Equal(paths[1], "/api/v1/organizations/team/spaces/dev/metrics/query")
}
