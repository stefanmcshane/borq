package platform

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"time"

	certmanagerv1 "github.com/cert-manager/cert-manager/pkg/apis/certmanager/v1"
	cmmeta "github.com/cert-manager/cert-manager/pkg/apis/meta/v1"
	certmanagerclient "github.com/cert-manager/cert-manager/pkg/client/clientset/versioned/typed/certmanager/v1"
	"github.com/stefanmcshane/borq/foundations/kubernetes"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// PocketIdCertificateIssuers describes currently ready management-cluster issuers.
type PocketIdCertificateIssuers struct {
	// Names lists ready, current-generation issuers in stable alphabetical order.
	Names []string
	// Default prefers the managed letsencrypt-cloudflare issuer, or one unambiguous known
	// production ACME issuer. It does not prove DNS coverage or credential access.
	Default string
}

// DiscoverPocketIdCertificateIssuers reads issuer status without changing cluster
// resources or requesting certificates. Unavailable clusters and missing CRDs
// return errors so callers can omit optional configuration hints.
func DiscoverPocketIdCertificateIssuers(ctx context.Context, connection kubernetes.Connection) (PocketIdCertificateIssuers, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	configuration := connection.RestConfig()
	// Kubernetes clients require a pointer to their transport configuration.
	client, err := certmanagerclient.NewForConfig(&configuration)
	if err != nil {
		return PocketIdCertificateIssuers{}, fmt.Errorf("connect to management certificate issuers: %w", err)
	}
	issuers, err := client.ClusterIssuers().List(ctx, metav1.ListOptions{})
	if err != nil {
		return PocketIdCertificateIssuers{}, fmt.Errorf("read management certificate issuers: %w", err)
	}
	return pocketIdCertificateIssuers(issuers.Items), nil
}

func pocketIdCertificateIssuers(issuers []certmanagerv1.ClusterIssuer) PocketIdCertificateIssuers {
	result := PocketIdCertificateIssuers{Names: []string{}}
	candidates := []string{}
	preferred := ""
	for _, issuer := range issuers {
		if issuer.Name == "" || issuer.DeletionTimestamp != nil {
			continue
		}
		ready := false
		for _, condition := range issuer.Status.Conditions {
			if condition.Type == certmanagerv1.IssuerConditionReady && condition.Status == cmmeta.ConditionTrue && condition.ObservedGeneration == issuer.Generation {
				ready = true
			}
		}
		if !ready {
			continue
		}
		result.Names = append(result.Names, issuer.Name)
		acme := issuer.Spec.ACME
		// An arbitrary ACME URL does not establish production trust. Restrict
		// automatic selection to Let's Encrypt's published production directory.
		if acme == nil || acme.Server != "https://acme-v02.api.letsencrypt.org/directory" || acme.SkipTLSVerify {
			continue
		}
		if generatedManagedDnsIssuer(issuer) {
			candidates = append(candidates, issuer.Name)
			preferred = issuer.Name
			continue
		}
		if len(acme.Solvers) != 1 {
			continue
		}
		solver := acme.Solvers[0]
		if solver.HTTP01 != nil || solver.DNS01 == nil {
			continue
		}
		if solver.DNS01.Cloudflare != nil {
			if selector := solver.Selector; selector != nil && (len(selector.MatchLabels) != 0 || len(selector.DNSNames) != 0 || len(selector.DNSZones) != 0) {
				if issuer.Name != CloudflareCertificateIssuer || checkNetworkOwner(&issuer) != nil || len(selector.MatchLabels) != 0 || len(selector.DNSNames) != 0 || len(selector.DNSZones) != 1 {
					continue
				}
			}
		} else {
			continue
		}
		candidates = append(candidates, issuer.Name)
		if issuer.Name == CloudflareCertificateIssuer && checkNetworkOwner(&issuer) == nil {
			preferred = issuer.Name
		}
	}
	slices.Sort(result.Names)
	if preferred != "" {
		result.Default = preferred
	} else if len(candidates) == 1 {
		result.Default = candidates[0]
	}
	return result
}

func generatedManagedDnsIssuer(issuer certmanagerv1.ClusterIssuer) bool {
	acme := issuer.Spec.ACME
	if issuer.Name != CloudflareCertificateIssuer || checkNetworkOwner(&issuer) != nil || acme == nil || len(acme.Solvers) == 0 || acme.PrivateKey.Name != "borq-letsencrypt-account" {
		return false
	}
	fallback := acme.Solvers[len(acme.Solvers)-1].DeepCopy()
	if fallback.HTTP01 == nil || fallback.HTTP01.GatewayHTTPRoute == nil || len(fallback.HTTP01.GatewayHTTPRoute.ParentRefs) != 1 {
		return false
	}
	parent := &fallback.HTTP01.GatewayHTTPRoute.ParentRefs[0]
	if parent.Group != nil && string(*parent.Group) == "gateway.networking.k8s.io" {
		parent.Group = nil
	}
	if parent.Kind != nil && string(*parent.Kind) == "Gateway" {
		parent.Kind = nil
	}
	expected := managedDnsIssuer(NetworkSettings{}).Spec.ACME.Solvers[0]
	if !reflect.DeepEqual(*fallback, expected) {
		return false
	}
	for _, solver := range acme.Solvers[:len(acme.Solvers)-1] {
		if solver.DNS01 == nil || solver.DNS01.Cloudflare == nil || solver.DNS01.Cloudflare.APIToken == nil || solver.Selector == nil {
			return false
		}
		name, found := strings.CutPrefix(solver.DNS01.Cloudflare.APIToken.Name, "borq-dns01-")
		if !found || name == "" || len(name) > 40 || strings.Contains(name, ".") || !managedDnsPublicName(name+".invalid") {
			return false
		}
		domain := ""
		if len(solver.Selector.DNSNames) == 1 && len(solver.Selector.DNSZones) == 0 {
			domain = solver.Selector.DNSNames[0]
		}
		if len(solver.Selector.DNSZones) == 1 && len(solver.Selector.DNSNames) == 0 {
			domain = "*." + solver.Selector.DNSZones[0]
		}
		if !managedDnsPublicName(strings.TrimPrefix(domain, "*.")) {
			return false
		}
		generated := managedDnsIssuer(NetworkSettings{ManagedDns: []ManagedDnsEntry{{Name: name, Domains: []string{domain}}}}).Spec.ACME.Solvers[0]
		if !reflect.DeepEqual(solver, generated) {
			return false
		}
	}
	return true
}
