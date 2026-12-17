package platform

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/stefanmcshane/borq/foundations/cloudflare"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// The retained network settings fence provider zones and credential references,
// so an accepted destroy plan cannot silently acquire another provider's scope.
func (state *destroyState) prepareManagedDnsDestroy(ctx context.Context, result *ManagementDestroyPlan, network NetworkSettings, tunnelState *unstructured.Unstructured, tunnelErr error, targets []string) error {
	if network.Cloudflare.DirectTarget != "" {
		targets = append(targets, network.Cloudflare.DirectTarget)
	}
	providers := map[string]cloudflare.Client{}
	for _, entry := range network.ManagedDnsEntries() {
		secret, err := state.client.Resource(schema.GroupVersionResource{Version: "v1", Resource: "secrets"}).Namespace(state.namespace).Get(ctx, entry.CredentialsRef, metav1.GetOptions{})
		if err != nil || secret.GetLabels()["app.kubernetes.io/managed-by"] != "borq" {
			return fmt.Errorf("owned credentials for managed DNS entry %s are required before destroy", entry.Name)
		}
		encoded, err := json.Marshal(secret.Object)
		if err != nil {
			return err
		}
		var credential corev1.Secret
		if json.Unmarshal(encoded, &credential) != nil || len(credential.Data["cloudflareApiToken"]) == 0 {
			return fmt.Errorf("stored credential for managed DNS entry %s is invalid", entry.Name)
		}
		provider, err := cloudflare.New(cloudflare.Config{ZoneID: entry.ZoneID, ApiToken: string(credential.Data["cloudflareApiToken"])})
		if err != nil {
			return err
		}
		providers[entry.Name] = provider
	}
	if tunnelErr == nil {
		if !destroyNetworkOwned(*tunnelState) {
			return errors.New("Cloudflare tunnel receipt is not owned by Borq")
		}
		data, _, _ := unstructured.NestedStringMap(tunnelState.Object, "data")
		entry, err := managementTunnelEntry(network, data["zoneId"], data["dnsConnection"])
		if err != nil {
			return err
		}
		state.dns = providers[entry.Name]
		state.tunnel = cloudflare.Tunnel{ID: data["tunnelId"], AccountID: data["accountId"], Name: data["name"]}
		state.tunnelHosts = managementTunnelHosts(Settings{Network: network})
		var storedHosts []string
		if data["zoneId"] != entry.ZoneID || json.Unmarshal([]byte(data["hosts"]), &storedHosts) != nil || !slices.Equal(storedHosts, state.tunnelHosts) {
			return errors.New("Cloudflare tunnel receipt routes differ from installed networking")
		}
		if err := state.dns.CleanupTunnelHosts(ctx, state.tunnel, state.owner, state.namespace, state.tunnelHosts, false); err != nil {
			return err
		}
		item := destroyObject{schema.GroupVersionResource{Version: "v1", Resource: "configmaps"}, *tunnelState}
		state.tunnelState = &item
		result.Resources = append(result.Resources, destroyIdentity(item))
		result.Actions = append(result.Actions, ManagementDestroyAction{"delete verified Cloudflare tunnel", "CloudflareTunnel", "", state.tunnel.ID})
		targets = append(targets, state.tunnel.ID+".cfargotunnel.com")
	} else if !apierrors.IsNotFound(tunnelErr) {
		return tunnelErr
	} else if network.Cloudflare.ExposureMode() == "tunnel" && slices.ContainsFunc(state.objects, func(item destroyObject) bool {
		return item.object.GetName() == "borq-cloudflared" || item.object.GetName() == "borq-management-public" || item.resource.Resource == "dnsendpoints"
	}) {
		return errors.New("Cloudflare tunnel receipt is missing; restore it before provider cleanup")
	}
	for _, entry := range network.ManagedDnsEntries() {
		input := cloudflare.DnsCleanupInput{OwnerID: state.owner, Namespace: state.namespace, Domain: strings.TrimPrefix(entry.Domains[0], "*."), Domains: entry.Domains, Targets: targets}
		if network.ManagedDns == nil {
			input.Domains = nil
		}
		provider := providers[entry.Name]
		records, err := provider.CleanupExternalDns(ctx, input)
		if err != nil {
			return err
		}
		state.dnsConnections = append(state.dnsConnections, destroyDnsConnection{provider, input})
		for _, record := range records {
			result.Actions = append(result.Actions, ManagementDestroyAction{"delete verified Cloudflare record", record.Type, "", record.Name})
		}
	}
	deployments, err := state.client.Resource(schema.GroupVersionResource{Group: "apps", Version: "v1", Resource: "deployments"}).Namespace(state.namespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		return err
	}
	for _, deployment := range deployments.Items {
		name := deployment.GetName()
		if !strings.HasPrefix(name, "external-dns-") {
			continue
		}
		known := slices.ContainsFunc(network.ManagedDns, func(entry ManagedDnsEntry) bool { return name == "external-dns-"+entry.Name })
		if !known || deployment.GetAnnotations()["meta.helm.sh/release-name"] != name || deployment.GetAnnotations()["meta.helm.sh/release-namespace"] != state.namespace || deployment.GetLabels()["app.kubernetes.io/managed-by"] != "Helm" {
			return fmt.Errorf("ExternalDNS controller %s is outside the configured managed releases", name)
		}
		item := destroyObject{schema.GroupVersionResource{Group: "apps", Version: "v1", Resource: "deployments"}, deployment}
		state.managedDnsControllers = append(state.managedDnsControllers, item)
		result.Resources = append(result.Resources, destroyIdentity(item))
		result.Actions = append(result.Actions, ManagementDestroyAction{"pause during cleanup, then resume", "Deployment", state.namespace, name})
	}
	if state.externalDns != nil {
		result.Resources = append(result.Resources, destroyIdentity(*state.externalDns))
		result.Actions = append(result.Actions, ManagementDestroyAction{"pause during cleanup, then resume", "Deployment", state.namespace, "external-dns"})
	}
	return nil
}
