package apps

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/matryer/is"
)

// TestNetworkMetrics owns application traffic scoping, labeled URL histories,
// bounded path selection and network failures independent of resource usage.
func TestNetworkMetrics(t *testing.T) {
	for _, unavailable := range []bool{false, true} {
		t.Run(fmt.Sprint(unavailable), func(t *testing.T) {
			assert := is.New(t)
			queries := []string{}
			backend := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
				query := request.URL.Query().Get("query")
				queries = append(queries, query)
				rangeQuery := strings.HasSuffix(request.URL.Path, "/query_range")
				trafficCounter := strings.Contains(query, "requests_total")
				if rangeQuery && trafficCounter {
					assert.Equal(request.URL.Query().Get("step"), "150")
					assert.Equal(request.URL.Query().Get("start"), "2026-10-24T01:05:00Z")
					assert.True(strings.Contains(query, "[300s]"))
				} else if rangeQuery {
					assert.Equal(request.URL.Query().Get("step"), "300")
					assert.Equal(request.URL.Query().Get("start"), "2026-10-24T01:00:00Z")
				} else {
					assert.Equal(request.URL.Query().Get("time"), "2026-10-24T02:00:00Z")
				}
				if unavailable {
					writer.WriteHeader(http.StatusServiceUnavailable)
					return
				}
				if strings.Contains(query, "traefik_router_requests_total") {
					assert.True(strings.Contains(query, `job="borq-traefik"`))
					if rangeQuery {
						_, _ = fmt.Fprint(writer, `{"status":"success","data":{"resultType":"matrix","result":[{"metric":{"code":"404"},"values":[[1792803600,"1"]]},{"metric":{"code":"200"},"values":[[1792803600,"2"]]}]}}`)
					} else {
						_, _ = fmt.Fprint(writer, `{"status":"success","data":{"resultType":"vector","result":[{"metric":{"code":"200"},"value":[1792803600,"120"]},{"metric":{"code":"404"},"value":[1792803600,"60"]}]}}`)
					}
					return
				}
				if strings.Contains(query, "borq_traefik_requests_total") {
					assert.True(strings.Contains(query, `job="borq-traefik-paths"`))
					if rangeQuery {
						_, _ = fmt.Fprint(writer, `{"status":"success","data":{"resultType":"matrix","result":[{"metric":{"path":"/users/123"},"values":[[1792803600,"2"]]},{"metric":{"path":"/users/456"},"values":[[1792803600,"1"]]}]}}`)
					} else {
						_, _ = fmt.Fprint(writer, `{"status":"success","data":{"resultType":"vector","result":[{"metric":{"path":"/users/456"},"value":[1792803600,"12"]},{"metric":{"path":"/users/123"},"value":[1792803600,"24"]}]}}`)
					}
					return
				}
				_, _ = fmt.Fprint(writer, `{"status":"success","data":{"resultType":"matrix","result":[{"values":[[1792803600,"0.025"],[1792803630,"NaN"]]}]}}`)
			}))
			defer backend.Close()
			manager, err := NewManager(context.Background(), NewInput{DatabasePath: filepath.Join(t.TempDir(), "state.sqlite"), PrometheusQueryUrl: backend.URL})
			assert.NoErr(err)
			defer func() { assert.NoErr(manager.Close()) }()
			start := time.Date(2026, 10, 24, 6, 30, 0, 0, time.FixedZone("test", 5*3600+1800))
			stored := spaceRecord{Space: Space{Organization: "acme", Cluster: "production", Namespace: "borq-012345678901234567890123"}}
			application := App{Name: "web", Ingresses: []Ingress{{Name: "public", Host: "web.test", Path: "/"}}}
			metrics := Metrics{Start: start, End: start.Add(time.Hour), StepSeconds: 300}
			result := manager.applicationNetworkMetrics(context.Background(), stored, application, metrics)
			for _, query := range queries {
				assert.True(strings.Contains(query, `borq_cluster="`+stableId("acme/production")+`"`))
				assert.True(strings.Contains(query, `httproute-borq-012345678901234567890123-web-public-gw-borq-012345678901234567890123-web-public-ep-websecure-0-eda173759a2e7af8ca45@kubernetesgateway`))
			}
			if unavailable {
				assert.True(result.Notice != "")
				assert.Equal(len(result.LatencySeconds), 0)
			} else {
				assert.Equal(result.Notice, "")
				assert.Equal(len(result.LatencySeconds), 1)
				assert.Equal(result.LatencySeconds[0].Value, 0.025)
				assert.Equal(len(result.RequestsByPath), 2)
				assert.Equal(result.RequestsByPath[0].Path, "/users/123")
				assert.Equal(result.RequestsByPath[0].TotalRequests, 24.0)
				assert.Equal(result.RequestsByPath[0].RequestsPerSecond[0].Value, 2.0)
				assert.Equal(result.RequestsByPath[1].Path, "/users/456")
				assert.Equal(len(result.RequestsByStatus), 2)
				assert.Equal(result.RequestsByStatus[0].Code, "200")
				assert.Equal(result.RequestsByStatus[0].TotalRequests, 120.0)
				assert.Equal(result.RequestsByStatus[0].RequestsPerSecond[0].Value, 2.0)
				assert.Equal(result.RequestsByStatus[1].Code, "404")
				assert.Equal(result.RequestsByStatus[1].TotalRequests, 60.0)
				for _, query := range queries[3:] {
					assert.True(strings.Contains(query, "topk(20, sum by (path) (increase("))
					assert.True(strings.Contains(query, "[3600s] @ "))
				}
			}
			count := len(queries)
			application.Ingresses = nil
			result = manager.applicationNetworkMetrics(context.Background(), stored, application, metrics)
			assert.Equal(len(queries), count)
			assert.True(strings.Contains(result.Notice, "public route"))
		})
	}
}

// TestNetworkMetricsRouterIdentity pins the controller's hashed identity contract,
// including names with the same normalized prefix and non-root path matching.
func TestNetworkMetricsRouterIdentity(t *testing.T) {
	assert := is.New(t)
	namespace := "borq-012345678901234567890123"
	route := Ingress{Name: "public", Host: "web.test", Path: "/api/"}
	assert.Equal(traefikRouterName(namespace, "web-api", route, "websecure"), "httproute-borq-012345678901234567890123-web-api-public-gw-borq-012345678901234567890123-web-api-public-ep-websecure-0-18b040a0c4e724595fe3@kubernetesgateway")
	assert.Equal(traefikRouterName(namespace, "web--api", route, "websecure"), "httproute-borq-012345678901234567890123-web-api-public-gw-borq-012345678901234567890123-web-api-public-ep-websecure-0-8a4b2e8bba3d755a6eac@kubernetesgateway")
}
