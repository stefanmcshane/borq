package apps

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"reflect"
	"strings"

	"github.com/stefanmcshane/borq/business/server/platform"
	"github.com/stefanmcshane/borq/foundations/cloudflare"
	"github.com/stefanmcshane/borq/foundations/kubernetes"
	"github.com/stefanmcshane/borq/foundations/logger"
	"github.com/stefanmcshane/borq/foundations/sqlite"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// Optional provider blocks preserve current integrations when a partial file omits them.
func (manager Manager) validateBootstrapNetwork(input *platform.NetworkSettings) error {
	if input == nil {
		return nil
	}
	if manager.runtime.managementBootstrapOnly {
		_, err := platform.NormalizeNetworkSettings(*input, manager.runtime.platformSettings.ClusterName)
		if err != nil {
			return fmt.Errorf("%w: %v", ErrInvalid, err)
		}
		return nil
	}
	wanted := *input
	current := manager.runtime.platformSettings.Network
	if wanted.ManagementHostname == "" {
		wanted.ManagementHostname = current.ManagementHostname
	}
	if wanted.ManagedDns == nil {
		wanted.ManagedDns = current.ManagedDns
	}
	if wanted.Tailscale == nil {
		wanted.Tailscale = current.Tailscale
	}
	if wanted.Cloudflare == nil {
		wanted.Cloudflare = current.Cloudflare
	} else if wanted.Cloudflare.WebhookImage == "" && current.Cloudflare != nil {
		cloudflare := *wanted.Cloudflare
		cloudflare.WebhookImage = current.Cloudflare.WebhookImage
		wanted.Cloudflare = &cloudflare
	}
	wanted, err := platform.NormalizeNetworkSettings(wanted, manager.runtime.platformSettings.ClusterName)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	current, err = platform.NormalizeNetworkSettings(current, manager.runtime.platformSettings.ClusterName)
	if err != nil {
		return err
	}
	if !reflect.DeepEqual(wanted, current) {
		return managementNetworkConflict{}
	}
	return nil
}

func (manager Manager) reconcileManagementNetwork(ctx context.Context, settings platform.Settings, report func(string)) error {
	for _, entry := range settings.Network.ManagedDnsEntries() {
		token, err := manager.managedDnsToken(ctx, entry)
		if err != nil {
			return err
		}
		provider, err := cloudflare.New(cloudflare.Config{ZoneID: entry.ZoneID, ApiToken: token})
		if err != nil {
			return errors.New("management DNS provider is not configured")
		}
		for _, domain := range entry.Domains {
			if err := provider.ValidateZone(ctx, strings.TrimPrefix(domain, "*.")); err != nil {
				return fmt.Errorf("Cloudflare credentials for %s cannot read the configured zone and DNS records", entry.Name)
			}
		}
	}
	state, err := platform.ReconcileManagementNetwork(ctx, platform.ManagementInput{KubeconfigPath: manager.runtime.managementKubeconfigPath, Settings: settings, ReportProgress: report})
	if err != nil {
		return err
	}
	_, previous, err := loadDocument[platform.NetworkState](ctx, manager.database, "management-network-state", "shared")
	if err != nil && !errors.Is(err, ErrNotFound) {
		return err
	}
	write, err := documentWrite("management-network-state", "shared", state, previous.Revision)
	if err != nil {
		return err
	}
	return manager.database.Commit(ctx, []sqlite.Write{write})
}

func (manager Manager) managedDnsToken(ctx context.Context, entry platform.ManagedDnsEntry) (string, error) {
	if entry.CredentialsRef == "borq-network-credentials" && entry.Name == "legacy" {
		credentials, err := manager.networkCredentials(ctx)
		return credentials["cloudflareApiToken"], err
	}
	client, namespace, err := manager.managementInputClient()
	if err != nil {
		return "", err
	}
	secret, err := client.CoreV1().Secrets(namespace).Get(ctx, entry.CredentialsRef, metav1.GetOptions{})
	if err != nil || secret.Labels["app.kubernetes.io/managed-by"] != "borq" || secret.Labels["app.kubernetes.io/part-of"] != "borq" || secret.Labels["app.kubernetes.io/name"] != entry.CredentialsRef || len(secret.OwnerReferences) != 0 || secret.DeletionTimestamp != nil || len(secret.Data["cloudflareApiToken"]) == 0 {
		return "", fmt.Errorf("managed DNS credential for %s is missing or owned outside Borq", entry.Name)
	}
	return string(secret.Data["cloudflareApiToken"]), nil
}

func (manager Manager) networkCredentials(ctx context.Context) (map[string]string, error) {
	connection, err := kubernetes.NewConnection(kubernetes.Config{KubeconfigPath: manager.runtime.managementKubeconfigPath}, logger.Logger{})
	if err != nil {
		return nil, errors.New("management network connection unavailable")
	}
	namespace := manager.runtime.platformSettings.Namespace
	if namespace == "" {
		namespace = platform.ManagementNamespace
	}
	secret, err := connection.Secrets().Get(ctx, namespace, "borq-network-credentials")
	if err != nil {
		return nil, errors.New("management network credentials unavailable")
	}
	return secret.Data, nil
}

func (manager Manager) validateNetworkPocketIdName(address string) error {
	parsed, err := url.Parse(address)
	if err != nil {
		return fmt.Errorf("%w: invalid Pocket ID address", ErrInvalid)
	}
	settings, err := manager.GetPlatformSettings(manager.runtime.context)
	if err != nil {
		return err
	}
	if parsed.Hostname() == platform.ManagementPublicHostname(settings) {
		return fmt.Errorf("%w: hostname %s is reserved for the management server", ErrInvalid, parsed.Hostname())
	}
	return manager.validateNetworkHostname(parsed.Hostname(), "management")
}

func (manager Manager) validateNetworkHostname(host, scope string) error {
	current, err := manager.GetPlatformSettings(manager.runtime.context)
	if err != nil {
		return err
	}
	settings := current.Network
	if settings.Cloudflare == nil || !networkDnsPublicHost(host, settings.Cloudflare.WildcardDomain) {
		return nil
	}
	if scope == "management" {
		if networkDnsManagementHost(host, settings.Cloudflare.WildcardDomain) {
			return nil
		}
		return fmt.Errorf("%w: managed identity hostname must be one name below %s", ErrInvalid, settings.Cloudflare.WildcardDomain)
	}
	if !networkDnsPublicHost(host, scope+"."+settings.Cloudflare.WildcardDomain) {
		// DNS01 cannot distinguish a name from its wildcard authorization. Disjoint
		// subtrees keep that authority inside the requesting cluster's namespace.
		return fmt.Errorf("%w: managed hostname %s must be within %s.%s", ErrInvalid, host, scope, settings.Cloudflare.WildcardDomain)
	}
	return nil
}
