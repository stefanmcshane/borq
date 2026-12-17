package platform

import (
	"bytes"
	"embed"
	"fmt"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"text/template"
	"time"

	"sigs.k8s.io/yaml"
)

// Component values and maintenance scripts are part of Borq's versioned catalog,
// rather than external configuration that can drift between installations.
//
//go:embed values/*.yaml values/*.py
var componentValues embed.FS

type component struct {
	Name string
	// Namespace overrides the installation's default for shared cluster controllers.
	Namespace string
	// Description explains the component's role in deployment infrastructure.
	Description  string
	Chart        string
	Repository   string
	Version      string
	Values       string
	InstallOrder int
	UpgradeOrder int
	// DependsOn must finish chart readiness and credential setup before this component starts.
	DependsOn []string
}

type valuesInput struct {
	Settings
	ClusterID          string
	NetworkOperatorTag string
	NetworkOwner       string
	ManagedDns         ManagedDnsEntry
	ManagedDnsPattern  string
}

func normalizeSettings(settings Settings) (Settings, error) {
	if err := ValidateComponentOverrides(settings.Components); err != nil {
		return Settings{}, err
	}
	settings, err := managedEndpointDefaults(settings)
	if err != nil {
		return Settings{}, err
	}
	settings.Profile = strings.TrimSpace(settings.Profile)
	if settings.Profile == "" {
		settings.Profile = "dev"
	}
	if settings.Profile == "prod" {
		settings.Profile = "production"
	}
	if settings.Profile != "dev" && settings.Profile != "production" {
		return Settings{}, fmt.Errorf("unsupported platform profile %q", settings.Profile)
	}
	if settings.Namespace == "" {
		settings.Namespace = ManagementNamespace
	}
	if settings.ClusterName == "" {
		settings.ClusterName = "management"
	}
	settings.Network, err = NormalizeNetworkSettings(settings.Network, settings.ClusterName)
	if err != nil {
		return Settings{}, err
	}
	if settings.StorageClass == "" {
		settings.StorageClass = "local-path"
	}
	if settings.Timeout <= 0 {
		settings.Timeout = 5 * time.Minute
	}
	for _, endpoint := range []string{settings.OpenBaoURL, settings.TelemetryURL, settings.LokiURL, settings.PrometheusURL} {
		if endpoint == "" {
			continue
		}
		parsed, err := url.Parse(endpoint)
		if err != nil || parsed.Host == "" || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.User != nil {
			return Settings{}, fmt.Errorf("platform endpoint must be an http(s) URL without credentials")
		}
	}
	return settings, nil
}

func managementCatalog(settings Settings, upgrade bool) []component {
	components := managementServiceCatalog(settings, upgrade)
	for index, definition := range networkSharedCatalog(settings) {
		definition.InstallOrder = 60 + index*10
		definition.UpgradeOrder = 60 + index*10
		components = append(components, definition)
	}
	return orderedComponents(overrideComponents(components, settings.Components), upgrade)
}

func managementServiceCatalog(settings Settings, upgrade bool) []component {
	components := []component{
		{Name: "openbao", Description: "Stores application and platform credentials.", Chart: "openbao", Repository: "https://openbao.github.io/openbao-helm", Version: "0.30.3", Values: "openbao-" + settings.Profile + ".yaml", InstallOrder: 10, UpgradeOrder: 20},
		{Name: "external-secrets", Description: "Syncs secrets from the management vault.", Chart: "external-secrets", Repository: "https://charts.external-secrets.io", Version: "2.5.0", Values: "external-secrets.yaml", InstallOrder: 20, UpgradeOrder: 10},
		{Name: "prometheus", Description: "Stores platform and application metrics.", Chart: "prometheus", Repository: "https://prometheus-community.github.io/helm-charts", Version: "29.36.2", Values: "prometheus.yaml", InstallOrder: 40, UpgradeOrder: 50},
		{Name: "loki", Description: "Stores platform and application logs.", Chart: "loki", Repository: "https://grafana.github.io/helm-charts", Version: "7.2.0", Values: "loki.yaml", InstallOrder: 50, UpgradeOrder: 40},
	}
	// This is the official published archive, served by the upstream GitHub
	// repository as well as charts.rustfs.com, which rejects some networks.
	if settings.Profile == "dev" || settings.S3.Bucket == "" {
		components = append(components, component{Name: "rustfs", Description: "Stores persistent managed PostgreSQL archives.", Chart: "https://raw.githubusercontent.com/rustfs/helm/main/rustfs-1.0.1.tgz", Version: "1.0.1", Values: "rustfs.yaml", InstallOrder: 30, UpgradeOrder: 30, DependsOn: []string{"openbao", "external-secrets"}})
	}
	if settings.Profile == "dev" {
		for index := range components {
			if components[index].Name == "loki" {
				components[index].DependsOn = []string{"rustfs"}
			}
		}
	}
	if settings.Network.ManagedDns != nil {
		for _, entry := range settings.Network.ManagedDns {
			definition := externalDnsComponent()
			definition.Name += "-" + entry.Name
			components = append(components, definition)
		}
	} else if settings.Network.Cloudflare != nil && settings.Network.Cloudflare.ZoneID != "" {
		components = append(components, externalDnsComponent())
	}
	return orderedComponents(overrideComponents(components, settings.Components), upgrade)
}

func targetCatalog(upgrade bool) []component {
	return orderedComponents(append(sharedCatalog(), []component{
		{Name: "external-secrets", Description: "Syncs application secrets from the management vault.", Chart: "external-secrets", Repository: "https://charts.external-secrets.io", Version: "2.5.0", Values: "external-secrets.yaml", InstallOrder: 20, UpgradeOrder: 20},
		{Name: "alloy", Description: "Collects application metrics and logs.", Chart: "alloy", Repository: "https://grafana.github.io/helm-charts", Version: "1.12.1", Values: "alloy.yaml", InstallOrder: 40, UpgradeOrder: 30, DependsOn: []string{"external-secrets"}},
		{Name: "snapshot-controller", Description: "Provides Kubernetes snapshot APIs and coordinates snapshots for compatible CSI storage.", Chart: "snapshot-controller", Repository: "https://piraeus.io/helm-charts/", Version: "5.2.0", Values: "snapshot-controller.yaml", InstallOrder: 50, UpgradeOrder: 50},
	}...), upgrade)
}

func sharedCatalog() []component {
	return []component{
		{Name: "cert-manager", Namespace: SystemNamespace, Description: "Issues and renews HTTPS certificates.", Chart: "cert-manager", Repository: "https://charts.jetstack.io", Version: "v1.21.1", Values: "cert-manager.yaml", InstallOrder: 10, UpgradeOrder: 10},
		{Name: "traefik", Namespace: SystemNamespace, Description: "Routes web traffic to management services and applications.", Chart: "traefik", Repository: "https://traefik.github.io/charts", Version: "42.0.0", Values: "traefik.yaml", InstallOrder: 30, UpgradeOrder: 40},
	}
}

func (definition component) releaseName() string {
	if definition.Name == "traefik" {
		return borqTraefikName
	}
	return definition.Name
}

func (definition component) namespace(fallback string) string {
	if definition.Namespace != "" {
		return definition.Namespace
	}
	return fallback
}

func orderedComponents(components []component, upgrade bool) []component {
	sort.Slice(components, func(left, right int) bool {
		if upgrade {
			return components[left].UpgradeOrder < components[right].UpgradeOrder
		}
		return components[left].InstallOrder < components[right].InstallOrder
	})
	return components
}

func renderComponentValues(definition component, input valuesInput) (map[string]any, error) {
	input.Namespace = definition.namespace(input.Namespace)
	if isExternalDnsComponent(definition) && definition.Name != "external-dns" {
		for _, entry := range input.Network.ManagedDns {
			if definition.Name == "external-dns-"+entry.Name {
				input.ManagedDns = entry
				patterns := make([]string, 0, len(entry.Domains))
				for _, domain := range entry.Domains {
					pattern := regexp.QuoteMeta(domain)
					if strings.HasPrefix(domain, "*.") {
						pattern = `(\*|[^.]+)\.` + regexp.QuoteMeta(strings.TrimPrefix(domain, "*."))
					}
					patterns = append(patterns, pattern)
				}
				input.ManagedDnsPattern = "^(" + strings.Join(patterns, "|") + ")$"
			}
		}
	}
	if input.NetworkOperatorTag == "" && input.Network.Tailscale != nil {
		input.NetworkOperatorTag = input.Network.Tailscale.OperatorTag
		if input.ClusterID == "" {
			input.NetworkOperatorTag = input.Network.Tailscale.ManagementOperatorTag
		}
	}
	source, err := componentValues.ReadFile("values/" + definition.Values)
	if err != nil {
		return nil, fmt.Errorf("load %s values: %w", definition.Name, err)
	}
	parsed, err := template.New(definition.Name).Funcs(template.FuncMap{
		"managementBucket":   ManagementBucketName,
		"quote":              strconv.Quote,
		"sharedS3SecretName": sharedS3SecretName,
		"s3Endpoint": func(endpoint string) string {
			location, err := url.Parse(endpoint)
			if err != nil {
				return ""
			}
			return location.Host
		},
		"s3Insecure": func(endpoint string) bool {
			location, err := url.Parse(endpoint)
			return err == nil && location.Scheme == "http"
		},
		"openBaoNodePort": func() int { return OpenBaoNodePort },
		"rustfsNodePort":  func() int { return RustfsNodePort },
		"podHistoryScript": func() (string, error) {
			script, err := componentValues.ReadFile("values/pod-history.py")
			return string(script), err
		},
	}).Parse(string(source))
	if err != nil {
		return nil, fmt.Errorf("parse %s values: %w", definition.Name, err)
	}
	var rendered bytes.Buffer
	if err := parsed.Execute(&rendered, input); err != nil {
		return nil, fmt.Errorf("expand %s values: %w", definition.Name, err)
	}
	var values map[string]any
	if err := yaml.UnmarshalStrict(rendered.Bytes(), &values); err != nil {
		return nil, fmt.Errorf("decode %s values: %w", definition.Name, err)
	}
	return mergeComponentValues(values, input.Components[definition.Name].Values), nil
}

func networkSharedCatalog(settings Settings) []component {
	definitions := sharedCatalog()
	if settings.Network.Tailscale != nil {
		definitions = append(definitions, tailscaleComponent())
	}
	return definitions
}

func networkTargetCatalog(settings Settings, upgrade bool) []component {
	definitions := targetCatalog(upgrade)
	if settings.Network.Tailscale != nil {
		definitions = append(definitions, tailscaleComponent())
	}
	return orderedComponents(overrideComponents(definitions, settings.Components), upgrade)
}

func tailscaleComponent() component {
	return component{Name: "tailscale-operator", Namespace: SystemNamespace, Description: "Connects this physical cluster to the management tailnet.", Chart: "tailscale-operator", Repository: "https://pkgs.tailscale.com/helmcharts", Version: "1.104.2", Values: "tailscale-operator.yaml", InstallOrder: 60, UpgradeOrder: 60}
}

func externalDnsComponent() component {
	return component{Name: "external-dns", Description: "Publishes management-authorized DNS records to Cloudflare.", Chart: "external-dns", Repository: "https://kubernetes-sigs.github.io/external-dns/", Version: "1.23.0", Values: "external-dns.yaml", InstallOrder: 90, UpgradeOrder: 90}
}

func isExternalDnsComponent(definition component) bool {
	return definition.Values == "external-dns.yaml"
}
