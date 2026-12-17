//go:build integration

package apps

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"testing"
	"time"

	"github.com/kballard/go-shellquote"
	"github.com/matryer/is"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"
)

// TestApplicationRolloutIntegration keeps real HTTP traffic flowing through
// Traefik while Kubernetes replaces two healthy replicas in an isolated namespace.
func TestApplicationRolloutIntegration(t *testing.T) {
	kubeconfig, origin := os.Getenv("BORQ_KUBECONFIG"), os.Getenv("BORQ_ROLLOUT_ORIGIN_URL")
	if kubeconfig == "" || origin == "" {
		t.Fatal("BORQ_KUBECONFIG and BORQ_ROLLOUT_ORIGIN_URL must identify a cluster with Borq Traefik")
	}
	assert := is.New(t)
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Minute)
	defer cancel()
	connection := Cluster{KubeconfigPath: kubeconfig}
	client, err := networkDnsClient(connection)
	assert.NoErr(err)
	namespace := fmt.Sprintf("rollout-%x", time.Now().UnixNano())
	assert.NoErr(client.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: namespace}}))
	t.Cleanup(func() {
		cleanup, stop := context.WithTimeout(context.Background(), 20*time.Second)
		defer stop()
		assert.NoErr(client.Delete(cleanup, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: namespace}}))
	})
	configuration, err := Merge(Configuration{}, patchFromJson(t, `{"apps":[{"name":"web","image":"nginx:1.27-alpine","port":80,"replicas":2,"ingresses":[{"name":"public","host":"web.rollout-test.invalid"}],"checks":{"readiness":{"periodSeconds":1},"startup":{"periodSeconds":1,"failureThreshold":30}}}]}`))
	assert.NoErr(err)
	applications, err := newClusterClient(connection)
	assert.NoErr(err)
	render := func(version int) Rendered {
		t.Helper()
		configuration.Apps[0].Command = shellquote.Join("/bin/sh", "-c", fmt.Sprintf(`sleep 2; printf 'server { listen 80; location / { return 200 "version-%d"; } }' > /etc/nginx/conf.d/default.conf; exec nginx -g 'daemon off;'`, version))
		rendered, err := renderWithEnv(configuration, namespace, namespace, "rollout", "borq", nil, ResourceScope{tunnelDomain: "rollout-test.invalid"}, nil, ManagementS3{})
		assert.NoErr(err)
		for _, manifest := range rendered.Manifests {
			if manifest["kind"] == "Gateway" || manifest["kind"] == "HTTPRoute" {
				manifest["metadata"].(map[string]any)["labels"].(map[string]any)["borq.run/network"] = "true"
			}
		}
		return rendered
	}
	httpClient := &http.Client{Timeout: 2 * time.Second}
	request := func(ctx context.Context) (string, error) {
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, origin, nil)
		if err != nil {
			return "", err
		}
		request.Host = "web.rollout-test.invalid"
		response, err := httpClient.Do(request)
		if err != nil {
			return "", err
		}
		defer response.Body.Close()
		body, err := io.ReadAll(io.LimitReader(response.Body, 1024))
		if err != nil {
			return "", err
		}
		if response.StatusCode != http.StatusOK {
			return "", fmt.Errorf("HTTP %d: %s", response.StatusCode, body)
		}
		return string(body), nil
	}
	waitVersion := func(version int) {
		t.Helper()
		for ctx.Err() == nil {
			body, err := request(ctx)
			if err == nil && body == fmt.Sprintf("version-%d", version) {
				return
			}
			select {
			case <-ctx.Done():
			case <-time.After(100 * time.Millisecond):
			}
		}
		t.Fatal("waiting for version", version, ctx.Err())
	}
	initial := render(0)
	assert.NoErr(applications.Apply(ctx, initial.Manifests, namespace))
	waitApplicationTunnelResources(t, ctx, applications, initial.Manifests, namespace)
	waitVersion(0)
	type trafficResult struct {
		requests int
		failures int
		examples []string
	}
	trafficCtx, stopTraffic := context.WithCancel(ctx)
	results := make(chan trafficResult, 1)
	go func() {
		result := trafficResult{}
		defer func() { results <- result }()
		ticker := time.NewTicker(5 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-trafficCtx.Done():
				return
			case <-ticker.C:
				body, err := request(trafficCtx)
				if trafficCtx.Err() != nil {
					return
				}
				if err == nil && body == "version-99" {
					err = fmt.Errorf("traffic reached the unready revision")
				}
				result.requests++
				if err != nil {
					result.failures++
					if len(result.examples) < 5 {
						result.examples = append(result.examples, err.Error())
					}
				}
			}
		}
	}()
	defer func() {
		stopTraffic()
		result := <-results
		t.Logf("rollout traffic: %d requests, %d failures; examples: %v", result.requests, result.failures, result.examples)
		assert.True(result.requests > 0)
		assert.Equal(result.failures, 0)
	}()
	for version := 1; version <= 3; version++ {
		next := render(version)
		assert.NoErr(applications.Apply(ctx, next.Manifests, namespace))
		waitApplicationTunnelResources(t, ctx, applications, next.Manifests, namespace)
		waitVersion(version)
	}
	configuration.Apps[0].Checks.Readiness.Port = 81
	unready := render(99)
	assert.NoErr(applications.Apply(ctx, unready.Manifests, namespace))
	revision := decodeResource[appsv1.Deployment](t, findManifest(t, unready, "Deployment", "web")).Spec.Template.Labels["borq.run/revision"]
	for {
		var pods corev1.PodList
		assert.NoErr(client.List(ctx, &pods, ctrlclient.InNamespace(namespace), ctrlclient.MatchingLabels{"borq.run/revision": revision}))
		started := false
		for _, pod := range pods.Items {
			for _, container := range pod.Status.ContainerStatuses {
				started = started || container.Started != nil && *container.Started && !container.Ready
			}
		}
		if started {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("waiting for the deliberately unready replacement:", ctx.Err())
		case <-time.After(100 * time.Millisecond):
		}
	}
	var deployment appsv1.Deployment
	assert.NoErr(client.Get(ctx, ctrlclient.ObjectKey{Namespace: namespace, Name: "web"}, &deployment))
	assert.True(deployment.Status.AvailableReplicas >= 2)
	waitVersion(3)
	configuration.Apps[0].Checks.Readiness.Port = 80
	recovered := render(4)
	assert.NoErr(applications.Apply(ctx, recovered.Manifests, namespace))
	waitApplicationTunnelResources(t, ctx, applications, recovered.Manifests, namespace)
	waitVersion(4)
}
