package apps

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/stefanmcshane/borq/business/server/platform"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/util/validation"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"
	gatewayv1 "sigs.k8s.io/gateway-api/apis/v1"
)

// ApplicationDomainStatus gives API, MCP and UI callers the same hostname setup guidance.
type ApplicationDomainStatus struct {
	// Hostname is the exact public hostname being assessed.
	Hostname string `json:"hostname"`
	// Status distinguishes setup requirements, provisioning, verified readiness and conflicts.
	Status string `json:"status"`
	// Managed indicates whether Borq can create the DNS record for this space.
	Managed bool `json:"managed"`
	// Message explains the next step without exposing provider credentials.
	Message string `json:"message"`
	// Target is the observed tunnel, load-balancer hostname or public IP, when known.
	Target string `json:"target,omitempty"`
	// RecordType is the DNS record kind to create at Hostname when Target is known.
	RecordType string `json:"recordType,omitempty"`
	// VerificationName identifies the TXT record binding a manually managed name to this space.
	VerificationName string `json:"verificationName,omitempty"`
	// VerificationValue is the non-secret TXT value the domain owner must publish.
	VerificationValue string `json:"verificationValue,omitempty"`
}

type applicationDomainSetupError struct{ status ApplicationDomainStatus }

func (err applicationDomainSetupError) Error() string { return err.status.Message }
func (err applicationDomainSetupError) Unwrap() error { return ErrInvalid }

// ApplicationDomainSetup exposes credential-free DNS steps on planning failures.
func ApplicationDomainSetup(err error) (ApplicationDomainStatus, bool) {
	var setup applicationDomainSetupError
	if errors.As(err, &setup) {
		return setup.status, true
	}
	return ApplicationDomainStatus{}, false
}

// GetApplicationDomainStatus checks a full hostname without reserving it or writing DNS.
func (manager Manager) GetApplicationDomainStatus(ctx context.Context, organization, space, application, hostname string) (ApplicationDomainStatus, error) {
	result := ApplicationDomainStatus{Hostname: hostname, Status: "setup_required"}
	if hostname != strings.ToLower(hostname) || len(validation.IsDNS1123Subdomain(hostname)) != 0 || !strings.Contains(hostname, ".") || networkDnsIsIp(hostname) {
		return result, applicationRouteError{"Enter one full public hostname, such as example.com or shop.example.com."}
	}
	stored, _, err := loadDocument[spaceRecord](ctx, manager.database, "space", spaceKey(organization, space))
	if err != nil {
		return result, err
	}
	if err := manager.checkApplicationHostnameOwner(ctx, hostname, stored.Space.ID); err != nil {
		result.Status, result.Message = "conflict", ApplicationRequestMessage(err)
		if result.Message == "" {
			return result, err
		}
		return result, nil
	}
	if err := manager.validateApplicationDnsAuthority(ctx, stored.Space, hostname); err != nil {
		result.Status, result.Message = "conflict", ApplicationRequestMessage(err)
		if result.Message == "" {
			return result, err
		}
		return result, nil
	}
	settings, err := manager.GetPlatformSettings(ctx)
	if err != nil {
		return result, err
	}
	_, result.Managed = settings.Network.ManagedDnsForHost(hostname)
	verificationOwner := ""
	if !result.Managed {
		owner, err := manager.applicationDomainVerificationOwner(ctx, stored.Space)
		if err != nil {
			return result, err
		}
		verificationOwner = owner
		result.VerificationName, result.VerificationValue = applicationDomainVerification(owner, hostname)
	}
	cluster, _, err := loadDocument[Cluster](ctx, manager.database, "cluster", organization+"/"+stored.Space.Cluster)
	if err != nil {
		return result, err
	}
	local, err := manager.applicationOnManagementCluster(ctx, cluster)
	if err != nil {
		return result, err
	}
	if local && settings.Network.Cloudflare != nil {
		if settings.Network.Cloudflare.ExposureMode() == "tunnel" {
			result.Target, err = platform.ReadManagementTunnel(ctx, platform.ManagementInput{KubeconfigPath: manager.runtime.managementKubeconfigPath, Settings: settings})
			if err != nil {
				result.Message = "The tunnel is not ready; retry after management networking finishes."
				result.Status = "pending"
				return result, nil
			}
		} else {
			result.Target = settings.Network.Cloudflare.DirectTarget
			if result.Target == "" {
				result.Target, err = applicationDomainGatewayTarget(ctx, Cluster{KubeconfigPath: manager.runtime.managementKubeconfigPath}, manager.networkDnsNamespace(), "borq-management-public", hostname)
				if err != nil {
					return result, err
				}
			}
		}
	}
	if result.Target != "" {
		result.RecordType = applicationDomainRecordType(result.Target)
	}
	if result.Managed {
		result.Status = "pending"
		result.Message = "Borq will create DNS automatically when this route is applied. Public access also requires routing and TLS to become ready."
	} else if local && settings.Network.Cloudflare != nil && settings.Network.Cloudflare.ExposureMode() == "tunnel" {
		result.Message = "Connect this domain's Cloudflare zone in the tunnel's account, or configure Cloudflare custom-hostname support. An external CNAME alone does not authorize a hostname on the tunnel."
	} else if result.Target != "" {
		result.Message = fmt.Sprintf("Create a %s record for %s pointing to %s, or connect its DNS provider. Direct HTTPS requires public port 80 for HTTP01 certificate validation and port 443 for application traffic.", result.RecordType, hostname, result.Target)
	} else {
		result.Message = "Point this hostname at the cluster's public load balancer, or connect its DNS provider. The public DNS target has not been observed yet. Direct HTTPS requires HTTP01 validation on public port 80."
	}
	if !result.Managed && !(local && settings.Network.Cloudflare != nil && settings.Network.Cloudflare.ExposureMode() == "tunnel") {
		if verifyApplicationDomainDns(ctx, verificationOwner, hostname) == nil {
			result.Status = "pending"
			result.Message = "Domain ownership is verified for this space. Keep the TXT record in place. Traffic DNS, routing, and HTTPS readiness have not been verified."
		}
	}
	for _, configured := range stored.Space.Configuration.Apps {
		if application != "" && configured.Name != application {
			continue
		}
		if slices.ContainsFunc(configured.Ingresses, func(route Ingress) bool { return route.Host == hostname }) {
			result.Message += " The hostname is present in the accepted app configuration; DNS and HTTPS readiness have not been verified by this assessment."
		}
	}
	return result, nil
}

func applicationDomainRecordType(target string) string {
	address, err := netip.ParseAddr(target)
	if err != nil {
		return "CNAME"
	}
	if address.Is4() {
		return "A"
	}
	return "AAAA"
}

func applicationDomainVerification(owner, hostname string) (string, string) {
	digest := sha256.Sum256([]byte("borq-domain/" + owner + "/" + hostname))
	return "_borq-verify." + hostname, "borq-verification=" + hex.EncodeToString(digest[:])
}

func verifyApplicationDomainDns(ctx context.Context, owner, hostname string) error {
	name, value := applicationDomainVerification(owner, hostname)
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	// Verify the public name without applying the resolver's search domains.
	records, err := net.DefaultResolver.LookupTXT(ctx, name+".")
	if err != nil || !slices.Contains(records, value) {
		return applicationDomainSetupError{ApplicationDomainStatus{Hostname: hostname, Status: "setup_required", Managed: false,
			Message:          fmt.Sprintf("Verify this domain for the space by adding TXT %s with value %s. GetApplicationRoutePolicy with hostname=%s returns the DNS setup instructions.", name, value, hostname),
			VerificationName: name, VerificationValue: value}}
	}
	return nil
}

func (manager Manager) applicationDomainVerificationOwner(ctx context.Context, space Space) (string, error) {
	organization, _, err := loadDocument[Organization](ctx, manager.database, "organization", space.Organization)
	if err != nil {
		return "", err
	}
	if organization.ID == "" {
		return "", applicationRouteError{"The organization needs an immutable identity before verifying a domain."}
	}
	return organization.ID + "/" + space.ID, nil
}

func (manager Manager) validateManualApplicationDomain(ctx context.Context, space Space, network platform.NetworkSettings, hostname string) error {
	cluster, _, err := loadDocument[Cluster](ctx, manager.database, "cluster", space.Organization+"/"+space.Cluster)
	if err != nil {
		return err
	}
	local, err := manager.applicationOnManagementCluster(ctx, cluster)
	if err != nil {
		return err
	}
	if local && network.Cloudflare != nil && network.Cloudflare.ExposureMode() == "tunnel" {
		return applicationRouteError{"This hostname is not configured on the tunnel. Connect its Cloudflare zone in the tunnel's account, or use a supported custom-hostname integration or direct ingress."}
	}
	owner, err := manager.applicationDomainVerificationOwner(ctx, space)
	if err != nil {
		return err
	}
	err = verifyApplicationDomainDns(ctx, owner, hostname)
	if setup, found := ApplicationDomainSetup(err); found {
		if local && network.Cloudflare != nil {
			setup.Target = network.Cloudflare.DirectTarget
			if setup.Target == "" {
				setup.Target, _ = applicationDomainGatewayTarget(ctx, Cluster{KubeconfigPath: manager.runtime.managementKubeconfigPath}, manager.networkDnsNamespace(), "borq-management-public", hostname)
			}
			if setup.Target != "" {
				setup.RecordType = applicationDomainRecordType(setup.Target)
			}
		}
		return applicationDomainSetupError{setup}
	}
	return err
}

func applicationDomainGatewayTarget(ctx context.Context, cluster Cluster, namespace, name, hostname string) (string, error) {
	client, err := networkDnsClient(cluster)
	if err != nil {
		return "", err
	}
	var gateway gatewayv1.Gateway
	if err := client.Get(ctx, ctrlclient.ObjectKey{Namespace: namespace, Name: name}, &gateway); err != nil {
		if apierrors.IsNotFound(err) {
			return "", nil
		}
		return "", err
	}
	if gateway.Labels["app.kubernetes.io/managed-by"] != "borq" || gateway.Spec.GatewayClassName != "borq-traefik" {
		return "", nil
	}
	addresses := []networkDnsAddress{}
	for _, address := range gateway.Status.Addresses {
		if address.Type == nil || *address.Type == gatewayv1.IPAddressType {
			addresses = append(addresses, networkDnsAddress{IP: address.Value})
		} else if *address.Type == gatewayv1.HostnameAddressType {
			addresses = append(addresses, networkDnsAddress{Hostname: address.Value})
		}
	}
	endpoints, err := networkDnsTargets(hostname, addresses)
	if err != nil || len(endpoints) == 0 {
		return "", err
	}
	endpoint := endpoints[0].(map[string]any)
	targets := endpoint["targets"].([]any)
	return targets[0].(string), nil
}
