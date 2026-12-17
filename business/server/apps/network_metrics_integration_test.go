//go:build integration

package apps

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"text/template"
	"time"

	"github.com/matryer/is"
	"github.com/stefanmcshane/borq/business/server/platform"
	"github.com/stefanmcshane/borq/foundations/observability"
	"github.com/stefanmcshane/borq/foundations/sqlite"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/clientcmd"
	"sigs.k8s.io/yaml"
)

// TestNetworkMetricsGatewayIntegration sends real HTTP traffic through rendered
// app Gateways and the pinned controller/collector, then executes the app queries
// against Prometheus. No controller status or traffic samples are fabricated.
func TestNetworkMetricsGatewayIntegration(t *testing.T) {
	assert := is.New(t)
	kubeconfig := os.Getenv("BORQ_MANAGEMENT_KUBECONFIG")
	if kubeconfig == "" {
		t.Fatal("BORQ_MANAGEMENT_KUBECONFIG is required")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	config, err := clientcmd.BuildConfigFromFlags("", kubeconfig)
	assert.NoErr(err)
	kube, err := kubernetes.NewForConfig(config)
	assert.NoErr(err)
	resources, err := dynamic.NewForConfig(config)
	assert.NoErr(err)
	namespace := "borq-" + stableId(strconv.FormatInt(time.Now().UnixNano(), 10))[:24]
	class := "traffic-" + strings.TrimPrefix(namespace, "borq-")
	stored := spaceRecord{Space: Space{Organization: "traffic-test", Cluster: namespace, Namespace: namespace}}
	cluster := stableId(stored.Space.Organization + "/" + stored.Space.Cluster)
	_, err = kube.CoreV1().Namespaces().Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: namespace}}, metav1.CreateOptions{})
	assert.NoErr(err)
	t.Cleanup(func() {
		cleanup, stop := context.WithTimeout(context.Background(), 20*time.Second)
		defer stop()
		_ = kube.CoreV1().Namespaces().Delete(cleanup, namespace, metav1.DeleteOptions{})
		_ = kube.RbacV1().ClusterRoleBindings().Delete(cleanup, class, metav1.DeleteOptions{})
		_ = kube.RbacV1().ClusterRoles().Delete(cleanup, class, metav1.DeleteOptions{})
		_ = resources.Resource(schema.GroupVersionResource{Group: "gateway.networking.k8s.io", Version: "v1", Resource: "gatewayclasses"}).Delete(cleanup, class, metav1.DeleteOptions{})
	})
	_, err = kube.CoreV1().ServiceAccounts(namespace).Create(ctx, &corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Name: "traffic"}}, metav1.CreateOptions{})
	assert.NoErr(err)
	_, err = kube.RbacV1().ClusterRoles().Create(ctx, &rbacv1.ClusterRole{ObjectMeta: metav1.ObjectMeta{Name: class}, Rules: []rbacv1.PolicyRule{
		{APIGroups: []string{"", "discovery.k8s.io", "gateway.networking.k8s.io"}, Resources: []string{"pods", "pods/log", "services", "endpoints", "endpointslices", "namespaces", "nodes", "nodes/proxy", "events", "secrets", "configmaps", "gatewayclasses", "gateways", "httproutes", "grpcroutes", "tcproutes", "tlsroutes", "referencegrants", "backendtlspolicies"}, Verbs: []string{"get", "list", "watch"}},
		{APIGroups: []string{"gateway.networking.k8s.io"}, Resources: []string{"gatewayclasses/status", "gateways/status", "httproutes/status", "grpcroutes/status", "referencegrants/status"}, Verbs: []string{"update", "patch"}},
	}}, metav1.CreateOptions{})
	assert.NoErr(err)
	_, err = kube.RbacV1().ClusterRoleBindings().Create(ctx, &rbacv1.ClusterRoleBinding{ObjectMeta: metav1.ObjectMeta{Name: class}, RoleRef: rbacv1.RoleRef{APIGroup: "rbac.authorization.k8s.io", Kind: "ClusterRole", Name: class}, Subjects: []rbacv1.Subject{{Kind: "ServiceAccount", Name: "traffic", Namespace: namespace}}}, metav1.CreateOptions{})
	assert.NoErr(err)
	gatewayClass := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "gateway.networking.k8s.io/v1", "kind": "GatewayClass", "metadata": map[string]any{"name": class, "labels": map[string]any{"traffic-fixture": class}}, "spec": map[string]any{"controllerName": "traefik.io/gateway-controller"}}}
	_, err = resources.Resource(schema.GroupVersionResource{Group: "gateway.networking.k8s.io", Version: "v1", Resource: "gatewayclasses"}).Create(ctx, gatewayClass, metav1.CreateOptions{})
	assert.NoErr(err)
	// Render the actual catalog files; only endpoints, namespace discovery and
	// controller selection differ from deployment so the fixture stays isolated.
	renderValues := func(name string, input any) map[string]any {
		t.Helper()
		source, err := os.ReadFile(filepath.Join("../platform/values", name+".yaml"))
		assert.NoErr(err)
		parsed, err := template.New(name).Funcs(template.FuncMap{"quote": strconv.Quote}).Parse(string(source))
		assert.NoErr(err)
		var output bytes.Buffer
		assert.NoErr(parsed.Execute(&output, input))
		var values map[string]any
		assert.NoErr(yaml.Unmarshal(output.Bytes(), &values))
		return values
	}
	values := renderValues("alloy", map[string]string{"Namespace": namespace, "ClusterID": cluster, "LokiURL": "http://loki.borq-mgmt.svc:3100/loki/api/v1/push", "PrometheusURL": "http://prometheus-server.borq-mgmt.svc/api/v1/write"})
	content := values["alloy"].(map[string]any)["configMap"].(map[string]any)["content"].(string)
	content = strings.ReplaceAll(content, platform.SystemNamespace, namespace)
	for _, role := range []string{"pod", "service"} {
		content = strings.ReplaceAll(content, `role = "`+role+`"`, `role = "`+role+`"`+"\n namespaces { names = ["+strconv.Quote(namespace)+"] }")
	}
	_, err = kube.CoreV1().ConfigMaps(namespace).Create(ctx, &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "collector"}, Data: map[string]string{"config.alloy": content}}, metav1.CreateOptions{})
	assert.NoErr(err)
	_, err = kube.CoreV1().Secrets(namespace).Create(ctx, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "telemetry"}, StringData: map[string]string{"TELEMETRY_TOKEN": "integration-test"}}, metav1.CreateOptions{})
	assert.NoErr(err)
	traefik := renderValues("traefik", nil)
	traefikLabels := traefik["deployment"].(map[string]any)["podLabels"].(map[string]any)
	access := traefik["accessLog"].(map[string]any)
	delete(access, "enabled")
	prometheus := traefik["metrics"].(map[string]any)["prometheus"].(map[string]any)
	serviceLabels := map[string]string{}
	for name, value := range prometheus["service"].(map[string]any)["labels"].(map[string]any) {
		serviceLabels[name] = value.(string)
	}
	delete(prometheus, "service")
	prometheus["entryPoint"] = "metrics"
	static, err := yaml.Marshal(map[string]any{"entryPoints": map[string]any{"web": map[string]any{"address": ":8000"}, "metrics": map[string]any{"address": ":9100"}}, "providers": map[string]any{"kubernetesGateway": map[string]any{"namespaces": []string{namespace}, "labelSelector": "traffic-fixture=" + class}}, "accessLog": access, "metrics": map[string]any{"prometheus": prometheus}})
	assert.NoErr(err)
	_, err = kube.CoreV1().ConfigMaps(namespace).Create(ctx, &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "traffic"}, Data: map[string]string{"traefik.yaml": string(static)}}, metav1.CreateOptions{})
	assert.NoErr(err)
	for _, fixture := range []struct {
		name, deploy, volume, mount string
		args                        []string
		ports                       []corev1.ContainerPort
	}{
		{"collector", "alloy", "collector", "/etc/alloy", []string{"run", "/etc/alloy/config.alloy", "--storage.path=/tmp/alloy"}, nil},
		{"traffic", "borq-traefik", "traffic", "/etc/traffic", []string{"--configFile=/etc/traffic/traefik.yaml"}, []corev1.ContainerPort{{Name: "web", ContainerPort: 8000}, {Name: "metrics", ContainerPort: 9100}}},
		{"traffic-peer", "borq-traefik", "traffic", "/etc/traffic", []string{"--configFile=/etc/traffic/traefik.yaml"}, []corev1.ContainerPort{{Name: "web", ContainerPort: 8000}, {Name: "metrics", ContainerPort: 9100}}},
	} {
		installed, err := kube.AppsV1().Deployments(platform.SystemNamespace).Get(ctx, fixture.deploy, metav1.GetOptions{})
		assert.NoErr(err)
		volumes := []corev1.Volume{{Name: "config", VolumeSource: corev1.VolumeSource{ConfigMap: &corev1.ConfigMapVolumeSource{LocalObjectReference: corev1.LocalObjectReference{Name: fixture.volume}}}}}
		mounts := []corev1.VolumeMount{{Name: "config", MountPath: fixture.mount}}
		if fixture.name == "collector" {
			volumes = append(volumes, corev1.Volume{Name: "telemetry", VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{SecretName: "telemetry"}}})
			mounts = append(mounts, corev1.VolumeMount{Name: "telemetry", MountPath: "/var/run/borq-telemetry", ReadOnly: true})
		}
		labels := map[string]string{"fixture": fixture.name}
		container := installed.Spec.Template.Spec.Containers[0].Name
		if fixture.deploy == "borq-traefik" {
			labels["fixture"] = "traffic"
			labels["borq.run/logs"] = "true"
			labels["borq.run/metrics"] = "true"
			for name, value := range traefikLabels {
				labels[name] = value.(string)
			}
			container = "edge-proxy"
		}
		_, err = kube.CoreV1().Pods(namespace).Create(ctx, &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: fixture.name, Labels: labels}, Spec: corev1.PodSpec{ServiceAccountName: "traffic", Containers: []corev1.Container{{Name: container, Image: installed.Spec.Template.Spec.Containers[0].Image, Args: fixture.args, Ports: fixture.ports, VolumeMounts: mounts}}, Volumes: volumes}}, metav1.CreateOptions{})
		assert.NoErr(err)
	}
	_, err = kube.CoreV1().Services(namespace).Create(ctx, &corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: "gateway-telemetry", Labels: serviceLabels, Annotations: map[string]string{"prometheus.io/scrape": "true", "prometheus.io/port": "9100", "prometheus.io/path": "/metrics"}}, Spec: corev1.ServiceSpec{Selector: map[string]string{"fixture": "traffic"}, Ports: []corev1.ServicePort{{Name: "web", Port: 8000}, {Name: "metrics", Port: 9100}}}}, metav1.CreateOptions{})
	assert.NoErr(err)
	port80 := 80
	app := defaultApp("web-api", &port80)
	app.Port = 80
	app.Image = "nginx:1.27.5"
	app.Command = `/bin/sh -ec 'mkdir -p /usr/share/nginx/html/users; echo ok > /usr/share/nginx/html/users/123; exec nginx -g "daemon off;"'`
	app.Checks.Readiness.Enabled = false
	app.Checks.Startup.Enabled = false
	app.Ingresses = []Ingress{{Name: "public", Host: "traffic.borq.test", Path: "/"}}

	other := app
	other.Name = "web--api"
	other.Ingresses = []Ingress{{Name: "public", Host: "other.borq.test", Path: "/"}}
	// An opted-in app may expose arbitrary Prometheus labels, including another
	// app's router identity. Discovery must prevent it impersonating Traefik.
	forgedRouter := traefikRouterName(namespace, app.Name, app.Ingresses[0], "web")
	other.Command = fmt.Sprintf(`/bin/sh -ec 'echo '\''traefik_router_requests_total{router="%s",code="500",job="borq-traefik"} 1000000'\'' > /usr/share/nginx/html/metrics; echo '\''borq_traefik_requests_total{router="%s",path="/forged",job="borq-traefik-paths"} 1000000'\'' >> /usr/share/nginx/html/metrics; exec nginx -g "daemon off;"'`, forgedRouter, forgedRouter)

	rendered, err := RenderWithEnv(Configuration{Apps: []App{app, other}}, namespace, "traffic-fixture", "traffic-plan", "borq", nil, ResourceScope{Organization: "traffic-test", Space: "test", Cluster: namespace, tunnelDomain: "borq.test"})
	assert.NoErr(err)
	for _, manifest := range rendered.Manifests {
		object := &unstructured.Unstructured{Object: manifest}
		resource := ""
		switch object.GetKind() {
		case "Deployment":
			resource = "deployments"
			if object.GetName() == other.Name {
				containers, _, err := unstructured.NestedSlice(object.Object, "spec", "template", "spec", "containers")
				assert.NoErr(err)
				containers[0].(map[string]any)["ports"] = []any{map[string]any{"name": "metrics", "containerPort": int64(80)}}
				assert.NoErr(unstructured.SetNestedSlice(object.Object, containers, "spec", "template", "spec", "containers"))
			}
		case "Service":
			resource = "services"
			if object.GetName() == other.Name {
				ports, _, err := unstructured.NestedSlice(object.Object, "spec", "ports")
				assert.NoErr(err)
				ports[0].(map[string]any)["targetPort"] = int64(80)
				assert.NoErr(unstructured.SetNestedSlice(object.Object, ports, "spec", "ports"))
			}
		case "Gateway":
			resource = "gateways"
			_ = unstructured.SetNestedField(object.Object, class, "spec", "gatewayClassName")
		case "HTTPRoute":
			resource = "httproutes"
		default:
			continue
		}
		labels := object.GetLabels()
		labels["traffic-fixture"] = class
		object.SetLabels(labels)
		gv, err := schema.ParseGroupVersion(object.GetAPIVersion())
		assert.NoErr(err)
		_, err = resources.Resource(gv.WithResource(resource)).Namespace(namespace).Create(ctx, object, metav1.CreateOptions{})
		assert.NoErr(err)
	}
	for ctx.Err() == nil {
		pod, err := kube.CoreV1().Pods(namespace).Get(ctx, "traffic", metav1.GetOptions{})
		assert.NoErr(err)
		if pod.Status.Phase == corev1.PodRunning {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("Traefik pod did not start")
		case <-time.After(time.Second):
		}
	}
	// Port forwarding preserves the real public Host header all the way to Traefik.
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	assert.NoErr(err)
	port := listener.Addr().(*net.TCPAddr).Port
	assert.NoErr(listener.Close())
	log, err := os.Create(filepath.Join(t.TempDir(), "forward.log"))
	assert.NoErr(err)
	t.Cleanup(func() { _ = log.Close() })
	forward := exec.CommandContext(ctx, "kubectl", "--kubeconfig", kubeconfig, "-n", namespace, "port-forward", "pod/traffic", fmt.Sprintf("%d:8000", port))
	forward.Stdout = log
	forward.Stderr = log
	assert.NoErr(forward.Start())
	t.Cleanup(func() { _ = forward.Process.Kill(); _ = forward.Wait() })
	manager, err := NewManager(ctx, NewInput{DatabasePath: filepath.Join(t.TempDir(), "state.sqlite"), ManagementKubeconfigPath: kubeconfig})
	assert.NoErr(err)
	defer func() { assert.NoErr(manager.Close()) }()
	store, err := observability.NewManagementClient(kubeconfig, platform.ManagementNamespace)
	assert.NoErr(err)
	manager.runtime.observability = store
	stored.Space.Name = "test"
	stored.Space.Configuration = Configuration{Apps: []App{app, other}}
	write, err := documentWrite("space", spaceKey(stored.Space.Organization, stored.Space.Name), stored, 0)
	assert.NoErr(err)
	assert.NoErr(manager.database.Commit(ctx, []sqlite.Write{write}))

	client := http.Client{Timeout: 2 * time.Second}
	var metrics Metrics
	var result *NetworkMetrics
	statuses := map[string]StatusMetrics{}
	ready := false
	for ctx.Err() == nil {
		for _, path := range []string{"/users/123", "/users/456"} {
			request, err := http.NewRequestWithContext(ctx, "GET", fmt.Sprintf("http://127.0.0.1:%d%s?token=private", port, path), nil)
			assert.NoErr(err)
			request.Host = app.Ingresses[0].Host
			response, err := client.Do(request)
			if err == nil {
				_, _ = io.Copy(io.Discard, response.Body)
				_ = response.Body.Close()
			}
		}
		request, err := http.NewRequestWithContext(ctx, "GET", fmt.Sprintf("http://127.0.0.1:%d/foreign", port), nil)
		assert.NoErr(err)
		request.Host = other.Ingresses[0].Host
		response, err := client.Do(request)
		if err == nil {
			_, _ = io.Copy(io.Discard, response.Body)
			_ = response.Body.Close()
		}
		metrics, err = manager.GetAppMetrics(ctx, TelemetryInput{Organization: stored.Space.Organization, Space: stored.Space.Name, Application: app.Name, Range: "30m"})
		assert.NoErr(err)
		result = metrics.Network
		jobs, err := store.Query(ctx, observability.QueryInput{Query: `count by (job) (rate(traefik_router_requests_total{borq_cluster=` + strconv.Quote(cluster) + `,job=~"borq-traefik|prometheus.scrape.service_metrics"}[2m]))`, Time: metrics.End})
		assert.NoErr(err)
		forged, err := store.Query(ctx, observability.QueryInput{Query: `count({__name__=~"traefik_router_requests_total|borq_traefik_requests_total",borq_cluster=` + strconv.Quote(cluster) + `,job="prometheus.scrape.pod_metrics"})`, Time: metrics.End})
		assert.NoErr(err)
		replicas, err := store.Query(ctx, observability.QueryInput{Query: `up{borq_cluster=` + strconv.Quote(cluster) + `,job="borq-traefik"} == 1`, Time: metrics.End})
		assert.NoErr(err)
		scraped := map[string]bool{}
		for _, replica := range replicas {
			scraped[replica.Labels["pod"]] = true
		}
		for _, status := range result.RequestsByStatus {
			statuses[status.Code] = status
		}
		forgeryCollected := len(forged) == 1 && forged[0].Sample.Value == 2
		singleJob := len(jobs) == 1 && jobs[0].Labels["job"] == "borq-traefik"
		if forgeryCollected && singleJob && len(replicas) == 2 && scraped["traffic"] && scraped["traffic-peer"] &&
			len(result.LatencySeconds) > 0 && len(result.RequestsByPath) == 2 && statuses["200"].TotalRequests > 0 &&
			statuses["404"].TotalRequests > 0 && len(metrics.CpuCores) > 0 && len(metrics.MemoryBytes) > 0 {
			ready = true
			break
		}
		select {
		case <-ctx.Done():
		case <-time.After(3 * time.Second):
		}
	}
	diagnostics, stop := context.WithTimeout(context.Background(), 5*time.Second)
	defer stop()
	tail := int64(20)
	logs, _ := kube.CoreV1().Pods(namespace).GetLogs("traffic", &corev1.PodLogOptions{TailLines: &tail}).DoRaw(diagnostics)
	if !ready {
		t.Fatalf("app query did not return Gateway traffic from the opted-in fixture: %+v; Traefik: %s", result, logs)
	}
	assert.Equal(result.Notice, "")
	assert.Equal(statuses["500"].Code, "")
	assert.True(len(statuses["200"].RequestsPerSecond) > 0)
	assert.True(len(statuses["404"].RequestsPerSecond) > 0)

	for _, path := range result.RequestsByPath {
		assert.True(path.Path == "/users/123" || path.Path == "/users/456")
		assert.True(len(path.RequestsPerSecond) > 0)
	}
	assert.True(!strings.Contains(string(logs), "private"))
	if receipt := os.Getenv("BORQ_NETWORK_METRICS_RECEIPT"); receipt != "" {
		encoded, err := json.Marshal(metrics)
		assert.NoErr(err)
		assert.NoErr(os.WriteFile(receipt, encoded, 0600))
	}
	assert.True(len(metrics.CpuCores) > 0)
	assert.True(len(metrics.MemoryBytes) > 0)
	t.Logf("real Gateway app query returned %d latency samples and paths %s, %s", len(result.LatencySeconds), result.RequestsByPath[0].Path, result.RequestsByPath[1].Path)
}
