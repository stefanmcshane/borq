package platform

import (
	"context"
	"fmt"
	"net"
	"regexp"
	"strings"

	"github.com/stefanmcshane/borq/foundations/kubernetes"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/util/validation"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"
)

// ManagedDnsEntry connects explicit public names to one provider zone and credential.
type ManagedDnsEntry struct {
	// Name is a stable identifier for this DNS connection and its controller.
	Name string `json:"name"`
	// Provider selects the DNS API; currently only cloudflare is supported.
	Provider string `json:"provider"`
	// ZoneID is the immutable provider zone identifier.
	ZoneID string `json:"zoneId"`
	// CredentialsRef references this installation's staged credential Secret.
	CredentialsRef string `json:"credentialsRef,omitempty"`
	// ApiToken is a write-only input removed before public configuration is stored.
	ApiToken string `json:"apiToken,omitempty"`
	// Domains permits exact names or single-label wildcard names without implicitly granting the apex.
	Domains []string `json:"domains"`
}

// ManagedDnsDomainMatches reports whether a configured name covers an exact hostname.
// Wildcards cover one additional label and never their bare suffix.
func ManagedDnsDomainMatches(domain, hostname string) bool {
	if !strings.HasPrefix(domain, "*.") {
		return domain == hostname
	}
	prefix, found := strings.CutSuffix(hostname, domain[1:])
	return found && prefix != "" && !strings.Contains(prefix, ".") && len(validation.IsDNS1123Label(prefix)) == 0
}

// ManagedDnsForHost selects the configured provider allowed to write an exact hostname.
// A missing match means externally managed DNS, not an invalid public route.
func (settings NetworkSettings) ManagedDnsForHost(hostname string) (ManagedDnsEntry, bool) {
	for _, entry := range settings.ManagedDnsEntries() {
		for _, domain := range entry.Domains {
			if ManagedDnsDomainMatches(domain, hostname) || settings.ManagedDns == nil && settings.Cloudflare != nil && (hostname == settings.Cloudflare.WildcardDomain || strings.HasSuffix(hostname, "."+settings.Cloudflare.WildcardDomain)) {
				return entry, true
			}
		}
	}
	return ManagedDnsEntry{}, false
}

// ManagedDnsEntries returns configured connections or the legacy single-zone connection.
func (settings NetworkSettings) ManagedDnsEntries() []ManagedDnsEntry {
	if settings.ManagedDns != nil {
		return settings.ManagedDns
	}
	if settings.Cloudflare == nil || settings.Cloudflare.WildcardDomain == "" {
		return nil
	}
	return []ManagedDnsEntry{{Name: "legacy", Provider: "cloudflare", ZoneID: settings.Cloudflare.ZoneID, CredentialsRef: "borq-network-credentials", ApiToken: settings.Cloudflare.ApiToken, Domains: []string{"*." + settings.Cloudflare.WildcardDomain}}}
}

func validateManagedDnsSettings(settings NetworkSettings) error {
	if settings.Cloudflare != nil && settings.Cloudflare.ApiToken != "" && (settings.ManagedDns != nil || settings.Cloudflare.ZoneID == "") {
		return fmt.Errorf("with managedDns, put apiToken on its DNS entry instead of network.cloudflare")
	}
	if host := settings.ManagementHostname; host != "" && !managedDnsPublicName(host) {
		return fmt.Errorf("network managementHostname must be one exact public DNS hostname")
	}
	if settings.ManagedDns != nil && settings.ManagementHostname == "" {
		return fmt.Errorf("network managementHostname is required with managedDns")
	}
	names := map[string]bool{}
	for index, entry := range settings.ManagedDns {
		if len(validation.IsDNS1123Label(entry.Name)) != 0 || len(entry.Name) > 40 {
			return fmt.Errorf("managed DNS entry name must be a DNS label of at most 40 characters")
		}
		if names[entry.Name] {
			return fmt.Errorf("duplicate managed DNS entry %s", entry.Name)
		}
		names[entry.Name] = true
		if entry.Provider != "cloudflare" {
			return fmt.Errorf("managed DNS entry %s: unsupported provider %q; supported provider: cloudflare", entry.Name, entry.Provider)
		}
		if !regexp.MustCompile(`^[a-f0-9]{32}$`).MatchString(entry.ZoneID) {
			return fmt.Errorf("managed DNS entry %s: zoneId must contain 32 hexadecimal characters", entry.Name)
		}
		if len(entry.Domains) == 0 {
			return fmt.Errorf("managed DNS entry %s requires at least one domain", entry.Name)
		}
		if entry.CredentialsRef != "" && entry.CredentialsRef != "borq-managed-dns-"+entry.Name {
			return fmt.Errorf("managed DNS entry %s: credentialsRef must reference borq-managed-dns-%s", entry.Name, entry.Name)
		}
		if entry.ApiToken != "" && entry.CredentialsRef != "" {
			return fmt.Errorf("managed DNS entry %s: supply apiToken or credentialsRef, not both", entry.Name)
		}
		domains := map[string]bool{}
		for _, domain := range entry.Domains {
			if !managedDnsPublicName(strings.TrimPrefix(domain, "*.")) || domains[domain] {
				return fmt.Errorf("managed DNS entry %s contains an invalid or duplicate domain", entry.Name)
			}
			domains[domain] = true
			for _, previous := range settings.ManagedDns[:index] {
				for _, other := range previous.Domains {
					if domain == other || ManagedDnsDomainMatches(domain, other) || ManagedDnsDomainMatches(other, domain) {
						return fmt.Errorf("managed DNS entries %s and %s overlap at %s", previous.Name, entry.Name, domain)
					}
				}
			}
		}
	}
	return nil
}

func managedDnsPublicName(host string) bool {
	return host == strings.ToLower(host) && strings.Contains(host, ".") && len(validation.IsDNS1123Subdomain(host)) == 0 && net.ParseIP(host) == nil && !strings.HasSuffix(host, ".localhost") && !strings.HasSuffix(host, ".local") && !strings.HasSuffix(host, ".internal")
}

func readManagedDnsCredential(ctx context.Context, client ctrlclient.Client, namespace string, entry ManagedDnsEntry) (corev1.Secret, error) {
	var secret corev1.Secret
	if entry.CredentialsRef != "borq-managed-dns-"+entry.Name || client.Get(ctx, ctrlclient.ObjectKey{Namespace: namespace, Name: entry.CredentialsRef}, &secret) != nil {
		return corev1.Secret{}, fmt.Errorf("managed DNS entry %s requires its staged provider credential", entry.Name)
	}
	if secret.Labels["app.kubernetes.io/managed-by"] != "borq" || secret.Labels["app.kubernetes.io/part-of"] != "borq" || secret.Labels["app.kubernetes.io/name"] != entry.CredentialsRef || len(secret.Data["cloudflareApiToken"]) == 0 {
		return corev1.Secret{}, fmt.Errorf("managed DNS credential for %s is missing or owned outside Borq", entry.Name)
	}
	return secret, nil
}

// The old release stays recoverable, but cannot race the per-connection workers
// after an installation switches from the legacy single-zone configuration.
func pauseLegacyDnsController(ctx context.Context, connection kubernetes.Connection, namespace string) error {
	client, err := networkClient(connection)
	if err != nil {
		return err
	}
	var deployment appsv1.Deployment
	err = client.Get(ctx, ctrlclient.ObjectKey{Namespace: namespace, Name: "external-dns"}, &deployment)
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if deployment.Annotations["meta.helm.sh/release-name"] != "external-dns" || deployment.Annotations["meta.helm.sh/release-namespace"] != namespace || deployment.Labels["app.kubernetes.io/managed-by"] != "Helm" {
		return fmt.Errorf("legacy ExternalDNS controller is outside the managed release")
	}
	if deployment.Spec.Replicas != nil && *deployment.Spec.Replicas == 0 {
		return nil
	}
	zero := int32(0)
	deployment.Spec.Replicas = &zero // Kubernetes distinguishes an explicit zero from default replicas.
	if err := client.Update(ctx, &deployment); err != nil {
		return err
	}
	return connection.Deployments().WaitForRollout(ctx, namespace, "external-dns")
}
