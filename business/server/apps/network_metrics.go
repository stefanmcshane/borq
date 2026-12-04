package apps

import (
	"context"
	"crypto/sha256"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/stefanmcshane/borq/foundations/observability"
)

// NetworkMetrics contains Traefik durations, URL path rates and response codes.
type NetworkMetrics struct {
	// LatencySeconds is the request-weighted mean duration observed by Traefik, including upstream processing.
	LatencySeconds []observability.Sample `json:"latencySeconds"`
	// RequestsByPath contains up to twenty busiest URL paths over the selected range.
	RequestsByPath []PathMetrics `json:"requestsByPath"`
	// RequestsByStatus sums response codes across this application's public routes.
	RequestsByStatus []StatusMetrics `json:"requestsByStatus"`
	// Notice reports unavailable traffic history independently of container metrics.
	Notice string `json:"notice"`
}

// PathMetrics is a request-rate history for one URL path, without query parameters.
type PathMetrics struct {
	// Path is the requested URL path, retaining individual resource IDs.
	Path string `json:"path"`
	// RequestsPerSecond is summed across methods, status codes and application routes.
	RequestsPerSecond []observability.Sample `json:"requestsPerSecond"`
}

// StatusMetrics contains one response code's rate and estimated count in the selected range.
type StatusMetrics struct {
	// Code is the HTTP response status emitted by Traefik.
	Code string `json:"code"`
	// TotalRequests estimates counter increases over the entire selected range.
	TotalRequests float64 `json:"totalRequests"`
	// RequestsPerSecond sums this code across methods, routes and controller replicas.
	RequestsPerSecond []observability.Sample `json:"requestsPerSecond"`
}

// The pointer marks network history as application-only in the shared metrics response.
func (manager Manager) applicationNetworkMetrics(ctx context.Context, stored spaceRecord, application App, metrics Metrics) *NetworkMetrics {
	result := &NetworkMetrics{LatencySeconds: []observability.Sample{}, RequestsByPath: []PathMetrics{}, RequestsByStatus: []StatusMetrics{}}
	if len(application.Ingresses) == 0 {
		result.Notice = "Add a public route to collect Traefik traffic metrics."
		return result
	}
	routers := []string{}
	for _, route := range application.Ingresses {
		for _, entryPoint := range []string{"web", "websecure"} {
			routers = append(routers, regexp.QuoteMeta(traefikRouterName(stored.Space.Namespace, application.Name, route, entryPoint)))
		}
	}
	selector := fmt.Sprintf(`{borq_cluster=%s,router=~%s}`, strconv.Quote(stableId(stored.Space.Organization+"/"+stored.Space.Cluster)), strconv.Quote(strings.Join(routers, "|")))
	window := strconv.Itoa(max(120, metrics.StepSeconds)) + "s"
	ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	// The pod and annotated Service both expose these counters. Use the pod scrape
	// once per controller replica, so counts do not depend on duplicate discovery.
	nativeSelector := strings.TrimSuffix(selector, "}") + `,job="borq-traefik"}`
	query := "sum(rate(traefik_router_request_duration_seconds_sum" + nativeSelector + "[" + window + "])) / sum(rate(traefik_router_request_duration_seconds_count" + nativeSelector + "[" + window + "]))"
	latency, err := manager.runtime.observability.QueryRange(ctx, observability.RangeInput{Query: query, Start: metrics.Start, End: metrics.End, Step: time.Duration(metrics.StepSeconds) * time.Second})
	if err != nil {
		result.Notice = "Traefik traffic metrics are temporarily unavailable. Check Traefik and the cluster collector, then refresh."
		return result
	}
	result.LatencySeconds = latency
	statusCounter := "traefik_router_requests_total" + nativeSelector
	query = "sum by (code) (rate(" + statusCounter + "[" + window + "]))"
	statuses, err := manager.runtime.observability.QueryRangeSeries(ctx, observability.RangeInput{Query: query, Start: metrics.Start, End: metrics.End, Step: time.Duration(metrics.StepSeconds) * time.Second})
	if err != nil {
		result.Notice = "Response codes are temporarily unavailable. Check Traefik and the cluster collector, then refresh."
	} else {
		query = "sum by (code) (increase(" + statusCounter + "[" + strconv.Itoa(int(metrics.End.Sub(metrics.Start).Seconds())) + "s]))"
		totals, totalErr := manager.runtime.observability.Query(ctx, observability.QueryInput{Query: query, Time: metrics.End})
		if totalErr != nil {
			result.Notice = "Response code totals are temporarily unavailable. Check the cluster collector, then refresh."
		} else {
			for _, status := range statuses {
				entry := StatusMetrics{Code: status.Labels["code"], RequestsPerSecond: status.Samples}
				for _, total := range totals {
					if total.Labels["code"] == entry.Code {
						entry.TotalRequests = total.Sample.Value
					}
				}
				result.RequestsByStatus = append(result.RequestsByStatus, entry)
			}
			sort.Slice(result.RequestsByStatus, func(i, j int) bool { return result.RequestsByStatus[i].Code < result.RequestsByStatus[j].Code })
		}
	}
	counter := "borq_traefik_requests_total" + strings.TrimSuffix(selector, "}") + `,job="borq-traefik-paths"}`
	// Fix the busiest paths at the range end so different evaluation steps cannot grow the response beyond twenty series.
	paths := "topk(20, sum by (path) (increase(" + counter + "[" + strconv.Itoa(int(metrics.End.Sub(metrics.Start).Seconds())) + "s] @ " + strconv.FormatInt(metrics.End.Unix(), 10) + ")))"
	query = "sum by (path) (rate(" + counter + "[" + window + "])) and on (path) " + paths
	series, err := manager.runtime.observability.QueryRangeSeries(ctx, observability.RangeInput{Query: query, Start: metrics.Start, End: metrics.End, Step: time.Duration(metrics.StepSeconds) * time.Second})
	if err != nil {
		result.Notice = "Requests per path are temporarily unavailable. Check the cluster collector, then refresh."
		return result
	}
	totals := map[string]float64{}
	for _, path := range series {
		result.RequestsByPath = append(result.RequestsByPath, PathMetrics{Path: path.Labels["path"], RequestsPerSecond: path.Samples})
		for _, sample := range path.Samples {
			totals[path.Labels["path"]] += sample.Value
		}
	}
	sort.Slice(result.RequestsByPath, func(left, right int) bool {
		leftPath, rightPath := result.RequestsByPath[left].Path, result.RequestsByPath[right].Path
		if totals[leftPath] == totals[rightPath] {
			return leftPath < rightPath
		}
		return totals[leftPath] > totals[rightPath]
	})
	if len(result.LatencySeconds) == 0 && len(result.RequestsByPath) == 0 && result.Notice == "" {
		result.Notice = "No Traefik traffic samples were collected for these routes in this range. For clusters created before traffic monitoring, upgrade Traefik and Alloy in cluster components to enable collection."
	} else if len(result.LatencySeconds) > 0 && len(result.RequestsByPath) == 0 && result.Notice == "" {
		result.Notice = "No URL path samples were collected in this range. If requests are continuing, upgrade Alloy in cluster components to enable per-path collection."
	}
	return result
}

// Traefik 3.7's Gateway provider hashes raw identities and the routing rule.
// The readable prefix alone is unsafe: normalization merges names such as web-api and web--api.
// Keep this aligned with the pinned controller's makeRouterName and buildMatchRule.
func traefikRouterName(namespace, application string, route Ingress, entryPoint string) string {
	name := application + "-" + route.Name
	pathRule := `PathPrefix("/")`
	if route.Path != "" && route.Path != "/" {
		path := strings.TrimSuffix(route.Path, "/")
		pathRule = fmt.Sprintf("(Path(%q) || PathPrefix(%q))", path, path+"/")
	}
	rule := fmt.Sprintf("Host(%q) && %s", route.Host, pathRule)
	identity := sha256.New()
	for _, part := range []string{namespace, name, namespace, name, entryPoint, "0"} {
		fmt.Fprintf(identity, "%d:%s", len(part), part)
	}
	identity.Write([]byte(rule))
	prefix := fmt.Sprintf("httproute-%s-%s-gw-%s-%s-ep-%s-0", namespace, name, namespace, name, entryPoint)
	prefix = strings.Join(strings.FieldsFunc(prefix, func(character rune) bool {
		return !unicode.IsLetter(character) && !unicode.IsNumber(character)
	}), "-")
	return fmt.Sprintf("%s-%.10x@kubernetesgateway", prefix, identity.Sum(nil))
}
