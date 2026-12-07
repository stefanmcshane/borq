//go:build integration

package observability

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/golang/snappy"
	"github.com/matryer/is"
	"github.com/prometheus/prometheus/prompb"
)

// TestTelemetryQueryStores proves the original JSON log counts and PromQL
// aggregation against real stores, including exclusion of another namespace.
func TestTelemetryQueryStores(t *testing.T) {
	assert := is.New(t)
	loki := queryTestStore(t, "grafana/loki:3.6.0", "3100", "/ready", "-config.file=/etc/loki/local-config.yaml")
	prometheus := queryTestStore(t, "prom/prometheus:v3.7.3", "9090", "/-/ready", "--config.file=/etc/prometheus/prometheus.yml", "--web.enable-remote-write-receiver")
	client := Client{LokiUrl: loki, PrometheusUrl: prometheus}
	now := time.Now().UTC()
	request := func(address, contentType string, body []byte, remoteWrite bool) {
		request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, address, bytes.NewReader(body))
		assert.NoErr(err)
		request.Header.Set("Content-Type", contentType)
		if remoteWrite {
			request.Header.Set("Content-Encoding", "snappy")
			request.Header.Set("X-Prometheus-Remote-Write-Version", "0.1.0")
		}
		response, err := (&http.Client{Timeout: 10 * time.Second}).Do(request)
		assert.NoErr(err)
		defer response.Body.Close()
		if response.StatusCode/100 != 2 {
			diagnostic, _ := io.ReadAll(io.LimitReader(response.Body, 2048))
			t.Fatalf("store rejected fixture: %d %s", response.StatusCode, diagnostic)
		}
	}
	var streams []map[string]any
	for _, namespace := range []string{"own", "foreign"} {
		values := [][2]string{}
		for index, message := range []string{`{"msg":"syllabus.print"}`, `{"msg":"syllabus.print"}`, `{"msg":"http.request.finished","route":"GET /api/syllabus","status":200}`, `{"msg":"http.request.finished","route":"GET /api/syllabus","status":500}`, `not-json`} {
			values = append(values, [2]string{fmt.Sprint(now.Add(-time.Minute + time.Duration(index)*time.Second).UnixNano()), message})
		}
		streams = append(streams, map[string]any{"stream": map[string]string{"borq_cluster": "test", "namespace": namespace, "borq_app": "feiseanna-web"}, "values": values})
	}
	body, err := json.Marshal(map[string]any{"streams": streams})
	assert.NoErr(err)
	request(loki+"/loki/api/v1/push", "application/json", body, false)
	write := prompb.WriteRequest{}
	for _, series := range []struct {
		namespace string
		value     float64
	}{{"own", 23}, {"foreign", 999}} {
		write.Timeseries = append(write.Timeseries, prompb.TimeSeries{Labels: []prompb.Label{{Name: "__name__", Value: "borq_query_fixture"}, {Name: "borq_cluster", Value: "test"}, {Name: "namespace", Value: series.namespace}}, Samples: []prompb.Sample{{Value: series.value, Timestamp: now.Add(-time.Second).UnixMilli()}}})
	}
	body, err = write.Marshal()
	assert.NoErr(err)
	request(prometheus+"/api/v1/write", "application/x-protobuf", snappy.Encode(nil, body), true)
	for _, test := range []struct{ language, query, want string }{
		{"logql", `sum(count_over_time({borq_app="feiseanna-web"} | json | msg="syllabus.print" | __error__="" [168h]))`, "2"},
		{"logql", `sum(count_over_time({borq_app="feiseanna-web"} | json | msg="http.request.finished" | route="GET /api/syllabus" | status=200 | __error__="" [168h]))`, "1"},
		{"promql", `sum(borq_query_fixture)`, "23"},
	} {
		t.Run(test.language+test.want, func(t *testing.T) {
			assert := is.New(t)
			query, err := ScopeExpression(test.query, test.language, "test", "own")
			assert.NoErr(err)
			result, err := client.Evaluate(t.Context(), ExpressionInput{Language: test.language, Query: query, Instant: true, End: time.Now().UTC(), Limit: 200})
			assert.NoErr(err)
			assert.Equal(result.ResultType, "vector")
			var samples []struct {
				Value [2]json.RawMessage `json:"value"`
			}
			assert.NoErr(json.Unmarshal(result.Result, &samples))
			assert.Equal(len(samples), 1)
			assert.Equal(string(samples[0].Value[1]), strconv.Quote(test.want))
		})
	}
}

func queryTestStore(t *testing.T, image, port, ready string, flags ...string) string {
	t.Helper()
	arguments := []string{"run", "--detach", "--memory=384m", "--cpus=1", "--publish", "127.0.0.1::" + port}
	if port == "3100" {
		arguments = append(arguments, "--tmpfs=/loki:rw,uid=10001,gid=10001,mode=0700")
	}
	arguments = append(append(arguments, image), flags...)
	command := exec.CommandContext(t.Context(), "docker", arguments...)
	var diagnostic bytes.Buffer
	command.Stderr = &diagnostic
	output, err := command.Output()
	if err != nil {
		t.Fatalf("start %s: %v: %s", image, err, diagnostic.String())
	}
	id := strings.TrimSpace(string(output))
	t.Cleanup(func() {
		if output, err := exec.Command("docker", "rm", "--force", "--volumes", id).CombinedOutput(); err != nil {
			t.Errorf("remove query fixture: %v: %s", err, output)
		}
	})
	output, err = exec.CommandContext(t.Context(), "docker", "port", id, port+"/tcp").CombinedOutput()
	if err != nil {
		t.Fatalf("read store port: %v: %s", err, output)
	}
	address := "http://" + strings.TrimSpace(string(output))
	deadline := time.Now().Add(45 * time.Second)
	for time.Now().Before(deadline) {
		request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, address+ready, nil)
		if err != nil {
			t.Fatal(err)
		}
		response, err := (&http.Client{Timeout: time.Second}).Do(request)
		if err == nil {
			response.Body.Close()
			if response.StatusCode == http.StatusOK {
				return address
			}
		}
		select {
		case <-t.Context().Done():
			t.Fatal("query fixture context ended")
		case <-time.After(200 * time.Millisecond):
		}
	}
	output, _ = exec.CommandContext(t.Context(), "docker", "logs", "--tail", "15", id).CombinedOutput()
	t.Fatalf("%s did not become ready: %s", image, output)
	return ""
}
