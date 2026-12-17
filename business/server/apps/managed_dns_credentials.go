package apps

import (
	"context"
	"fmt"
	"slices"

	"github.com/stefanmcshane/borq/business/server/platform"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

type managedDnsCredential struct {
	// Kubernetes Secret operations require the resource pointer returned by the client.
	secret *corev1.Secret
	create bool
}

func validateManagedDnsTransition(current, requested platform.NetworkSettings) error {
	if current.ManagedDns == nil && current.Cloudflare != nil && current.Cloudflare.ZoneID != "" {
		return fmt.Errorf("%w: migrate the installed legacy ExternalDNS controller before switching to managedDns; the existing configuration is retained", ErrConflict)
	}
	for _, previous := range current.ManagedDns {
		index := slices.IndexFunc(requested.ManagedDns, func(entry platform.ManagedDnsEntry) bool { return entry.Name == previous.Name })
		if index < 0 {
			return fmt.Errorf("%w: managed DNS connection %s cannot be removed or renamed until its DNS records and controller are explicitly migrated", ErrConflict, previous.Name)
		}
		next := requested.ManagedDns[index]
		if next.Provider != previous.Provider || next.ZoneID != previous.ZoneID {
			return fmt.Errorf("%w: managed DNS connection %s cannot change provider or zone without explicitly migrating its records and controller", ErrConflict, previous.Name)
		}
		for _, previousDomain := range previous.Domains {
			covered := slices.ContainsFunc(next.Domains, func(domain string) bool {
				return domain == previousDomain || platform.ManagedDnsDomainMatches(domain, previousDomain)
			})
			if !covered {
				return fmt.Errorf("%w: managed DNS connection %s cannot stop managing %s until its DNS records are explicitly migrated", ErrConflict, previous.Name, previousDomain)
			}
		}
	}
	return nil
}

// Validate every credential before writing any of them, so an invalid later
// entry cannot rotate an earlier connection while rejecting the configuration.
func (manager Manager) prepareManagedDnsCredentials(ctx context.Context, network *platform.NetworkSettings) ([]managedDnsCredential, error) {
	client, namespace, err := manager.managementInputClient()
	if err != nil {
		return nil, err
	}
	credentials := []managedDnsCredential{}
	for index := range network.ManagedDns {
		entry := &network.ManagedDns[index]
		name := "borq-managed-dns-" + entry.Name
		secret, err := client.CoreV1().Secrets(namespace).Get(ctx, name, metav1.GetOptions{})
		create := apierrors.IsNotFound(err)
		if err != nil && !create {
			return nil, fmt.Errorf("could not read managed DNS credential for %s", entry.Name)
		}
		if create {
			secret = &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace,
				Labels: map[string]string{"app.kubernetes.io/managed-by": "borq", "app.kubernetes.io/part-of": "borq", "app.kubernetes.io/name": name}}, Data: map[string][]byte{}}
		} else if secret.Labels["app.kubernetes.io/managed-by"] != "borq" || secret.Labels["app.kubernetes.io/part-of"] != "borq" || secret.Labels["app.kubernetes.io/name"] != name || len(secret.OwnerReferences) != 0 || secret.DeletionTimestamp != nil {
			return nil, fmt.Errorf("%w: managed DNS credential for %s is owned outside Borq", ErrConflict, entry.Name)
		}
		if entry.ApiToken != "" {
			if secret.Data == nil {
				secret.Data = map[string][]byte{}
			}
			secret.Data["cloudflareApiToken"] = []byte(entry.ApiToken)
		}
		if len(secret.Data["cloudflareApiToken"]) == 0 {
			return nil, fmt.Errorf("%w: managed DNS entry %s requires an explicit apiToken on its first apply", ErrInvalid, entry.Name)
		}
		entry.ApiToken, entry.CredentialsRef = "", name
		credentials = append(credentials, managedDnsCredential{secret: secret, create: create})
	}
	return credentials, nil
}
