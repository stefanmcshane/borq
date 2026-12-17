package apps

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/matryer/is"
	"github.com/stefanmcshane/borq/business/server/platform"
	"golang.org/x/net/dns/dnsmessage"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// TestManualDomainAssessmentVerification observes real DNS TXT replies and only
// completes ownership setup for the organization and space named by that proof.
func TestManualDomainAssessmentVerification(t *testing.T) {
	assert := is.New(t)
	cluster := newManagerCluster(t, managerClusterOptions{})
	manager := openTestManager(t, filepath.Join(t.TempDir(), "state.sqlite"), time.Second)
	manager.runtime.platformSettings.Network = platform.NetworkSettings{ManagementHostname: "control.example.test", ManagedDns: []platform.ManagedDnsEntry{}}
	space := createManagerEnvironment(t, manager, cluster, "production")
	owner, err := manager.applicationDomainVerificationOwner(t.Context(), space)
	assert.NoErr(err)
	name, proof := applicationDomainVerification(owner, "customer.example.test")
	server, err := net.ListenPacket("udp", "127.0.0.1:0")
	assert.NoErr(err)
	done := make(chan struct{})
	go func() {
		defer close(done)
		buffer := make([]byte, 4096)
		for {
			length, address, err := server.ReadFrom(buffer)
			if err != nil {
				return
			}
			var message dnsmessage.Message
			if message.Unpack(buffer[:length]) != nil || len(message.Questions) != 1 {
				continue
			}
			question := message.Questions[0]
			message.Header.Response, message.Header.Authoritative, message.Header.RecursionAvailable = true, true, true
			if question.Name.String() == name+"." && question.Type == dnsmessage.TypeTXT {
				message.Answers = []dnsmessage.Resource{{Header: dnsmessage.ResourceHeader{Name: question.Name, Type: dnsmessage.TypeTXT, Class: dnsmessage.ClassINET, TTL: 1}, Body: &dnsmessage.TXTResource{TXT: []string{proof}}}}
			} else {
				message.Header.RCode = dnsmessage.RCodeNameError
			}
			encoded, err := message.Pack()
			if err == nil {
				_, _ = server.WriteTo(encoded, address)
			}
		}
	}()
	previous := net.DefaultResolver
	net.DefaultResolver = &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "udp", server.LocalAddr().String())
	}}
	t.Cleanup(func() {
		net.DefaultResolver = previous
		_ = server.Close()
		<-done
	})
	status, err := manager.GetApplicationDomainStatus(t.Context(), "acme", "production", "web", "customer.example.test")
	assert.NoErr(err)
	assert.Equal(status.Status, "pending")
	assert.True(strings.Contains(status.Message, "ownership is verified"))
	otherSpace := createManagerEnvironment(t, manager, cluster, "other")
	status, err = manager.GetApplicationDomainStatus(t.Context(), "acme", otherSpace.Name, "web", "customer.example.test")
	assert.NoErr(err)
	assert.Equal(status.Status, "setup_required")
}

// TestManualDomainVerification binds proof to both the immutable owner and the
// exact hostname, and refuses deployment when DNS verification cannot complete.
func TestManualDomainVerification(t *testing.T) {
	assert := is.New(t)
	name, proof := applicationDomainVerification("organization-one/space", "example.com")
	assert.Equal(name, "_borq-verify.example.com")
	_, otherOwner := applicationDomainVerification("organization-two/space", "example.com")
	_, otherHostname := applicationDomainVerification("organization-one/space", "shop.example.com")
	assert.True(proof != otherOwner)
	assert.True(proof != otherHostname)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	err := verifyApplicationDomainDns(ctx, "organization-one/space", "example.com")
	assert.True(errors.Is(err, ErrInvalid))
	setup, ok := ApplicationDomainSetup(err)
	assert.True(ok)
	assert.Equal(setup.Status, "setup_required")
	assert.Equal(setup.VerificationName, name)
	assert.Equal(setup.VerificationValue, proof)
}

// TestManagedDnsNetworkConfiguration owns private credential staging and real
// close/reopen persistence for multiple zones, including a manual Borq hostname.
func TestManagedDnsNetworkConfiguration(t *testing.T) {
	assert := is.New(t)
	fixture := newManagementInputFixture(t)
	manager, err := NewManager(t.Context(), fixture.input)
	assert.NoErr(err)
	defer func() { _ = manager.Close() }()
	configuration := ManagementConfiguration{Network: &platform.NetworkSettings{ManagementHostname: "borq.manual.test", ManagedDns: []platform.ManagedDnsEntry{
		{Name: "primary", Provider: "cloudflare", ZoneID: strings.Repeat("a", 32), ApiToken: "first-private-token", Domains: []string{"example.com", "*.example.com"}},
		{Name: "other", Provider: "cloudflare", ZoneID: strings.Repeat("b", 32), ApiToken: "second-private-token", Domains: []string{"another.test"}},
	}}}
	assert.NoErr(manager.applyManagementNetworkConfiguration(t.Context(), configuration))
	assert.Equal(configuration.Network.ManagedDns[0].ApiToken, "first-private-token")
	assert.NoErr(manager.Close())
	manager, err = NewManager(t.Context(), fixture.input)
	assert.NoErr(err)
	settings, err := manager.GetPlatformSettings(t.Context())
	assert.NoErr(err)
	assert.Equal(settings.BorqPublicURL, "https://borq.manual.test")
	assert.Equal(platform.ManagementPublicHostname(settings), "borq.manual.test")
	client, namespace, err := manager.managementInputClient()
	assert.NoErr(err)
	for index, entry := range settings.Network.ManagedDns {
		assert.Equal(entry.ApiToken, "")
		assert.Equal(entry.CredentialsRef, "borq-managed-dns-"+entry.Name)
		secret, err := client.CoreV1().Secrets(namespace).Get(t.Context(), entry.CredentialsRef, metav1.GetOptions{})
		assert.NoErr(err)
		assert.Equal(string(secret.Data["cloudflareApiToken"]), []string{"first-private-token", "second-private-token"}[index])
	}
	exported, err := manager.GetManagementConfiguration(t.Context())
	assert.NoErr(err)
	encoded, err := json.Marshal(exported)
	assert.NoErr(err)
	assert.True(!strings.Contains(string(encoded), "private-token"))
	assert.NoErr(manager.applyManagementNetworkConfiguration(t.Context(), exported))
	changed := *exported.Network
	changed.ManagedDns = append([]platform.ManagedDnsEntry{}, changed.ManagedDns[:1]...)
	err = manager.applyManagementNetworkConfiguration(t.Context(), ManagementConfiguration{Network: &changed})
	assert.True(errors.Is(err, ErrConflict))
	assert.True(strings.Contains(err.Error(), "cannot be removed or renamed"))
	changed.ManagedDns = append([]platform.ManagedDnsEntry{}, exported.Network.ManagedDns...)
	changed.ManagedDns[0].Domains = []string{"example.com"}
	err = manager.applyManagementNetworkConfiguration(t.Context(), ManagementConfiguration{Network: &changed})
	assert.True(errors.Is(err, ErrConflict))
	assert.True(strings.Contains(err.Error(), "cannot stop managing *.example.com"))
	retained, err := manager.GetPlatformSettings(t.Context())
	assert.NoErr(err)
	assert.Equal(len(retained.Network.ManagedDns), 2)
	assert.Equal(retained.Network.ManagedDns[0].Domains, []string{"example.com", "*.example.com"})
}

// TestManagedDnsRuntimeExportRedactsProviderTokens covers installations started
// with inline network settings before a saved configuration exists.
func TestManagedDnsRuntimeExportRedactsProviderTokens(t *testing.T) {
	assert := is.New(t)
	const runtimeToken = "private-runtime-token"
	network, err := platform.NormalizeNetworkSettings(platform.NetworkSettings{
		ManagementHostname: "control.example.com",
		ManagedDns: []platform.ManagedDnsEntry{
			{Name: "primary", Provider: "cloudflare", ZoneID: strings.Repeat("a", 32), ApiToken: runtimeToken, Domains: []string{"example.com"}},
		},
	}, "")
	assert.NoErr(err)
	manager, err := NewManager(t.Context(), NewInput{
		DatabasePath:     filepath.Join(t.TempDir(), "state.sqlite"),
		PlatformSettings: platform.Settings{Network: network},
	})
	assert.NoErr(err)
	defer func() { _ = manager.Close() }()
	exported, err := manager.GetManagementConfiguration(t.Context())
	assert.NoErr(err)
	assert.Equal(exported.Network.ManagedDns[0].ApiToken, "")
	safe, err := manager.safeManagementNetwork(t.Context())
	assert.NoErr(err)
	encoded, err := json.Marshal(safe)
	assert.NoErr(err)
	assert.True(!strings.Contains(string(encoded), runtimeToken))
	settings, err := manager.GetPlatformSettings(t.Context())
	assert.NoErr(err)
	assert.Equal(settings.Network.ManagedDns[0].ApiToken, runtimeToken)
}

// TestManagedDnsCredentialValidation rejects incomplete multi-zone inputs before
// writing any credential and preserves the installation's existing configuration.
func TestManagedDnsCredentialValidation(t *testing.T) {
	assert := is.New(t)
	fixture := newManagementInputFixture(t)
	manager, err := NewManager(t.Context(), fixture.input)
	assert.NoErr(err)
	defer manager.Close()
	err = manager.applyManagementNetworkConfiguration(t.Context(), ManagementConfiguration{Network: &platform.NetworkSettings{ManagementHostname: "borq.example.com", ManagedDns: []platform.ManagedDnsEntry{
		{Name: "primary", Provider: "cloudflare", ZoneID: strings.Repeat("a", 32), ApiToken: "first-token", Domains: []string{"*.example.com"}},
		{Name: "other", Provider: "cloudflare", ZoneID: strings.Repeat("b", 32), Domains: []string{"another.test"}},
	}}})
	assert.True(errors.Is(err, ErrInvalid))
	assert.True(strings.Contains(err.Error(), "other requires an explicit apiToken"))
	fixture.mutex.Lock()
	defer fixture.mutex.Unlock()
	assert.Equal(len(fixture.secrets), 0)
	assert.Equal(fixture.updates, 0)
}

// TestManagedDnsApplicationRoutes owns server planning of exact and wildcard
// names and freezes the selected DNS and tunnel scope for acceptance rechecks.
func TestManagedDnsApplicationRoutes(t *testing.T) {
	assert := is.New(t)
	cluster := newManagerCluster(t, managerClusterOptions{})
	cluster.store(map[string]any{"apiVersion": "v1", "kind": "Namespace", "metadata": map[string]any{"name": "kube-system", "uid": "managed-dns-cluster"}})
	input := NewInput{DatabasePath: filepath.Join(t.TempDir(), "state.sqlite"), ManagementKubeconfigPath: cluster.kubeconfig, RolloutTimeout: time.Second,
		PlatformSettings: platform.Settings{Network: platform.NetworkSettings{ManagementHostname: "control.example.com", Cloudflare: &platform.CloudflareSettings{Exposure: "tunnel"}, ManagedDns: []platform.ManagedDnsEntry{
			{Name: "primary", Provider: "cloudflare", ZoneID: strings.Repeat("a", 32), Domains: []string{"example.com", "*.example.com"}},
		}}}}
	manager, err := NewManager(t.Context(), input)
	assert.NoErr(err)
	defer manager.Close()
	createManagerEnvironment(t, manager, cluster, "production")
	policy, err := manager.GetApplicationRoutePolicy(t.Context(), "acme", "production", "web")
	assert.NoErr(err)
	assert.Equal(policy.Hosts, []string{"*.example.com", "example.com"})
	var reviewed Plan
	for _, hostname := range []string{"example.com", "shop.example.com"} {
		plan, err := manager.Plan(t.Context(), managerPlanInput(t, "production", applicationRouteTestPatch(hostname)))
		assert.NoErr(err)
		for _, manifest := range plan.Manifests {
			assert.True(manifest["kind"] != "Certificate")
		}
		assert.Equal(planRouteDomains(plan.Values["tunnelDomains"]), []string{"*.example.com", "example.com"})
		reviewed = plan
	}
	_, err = manager.Plan(t.Context(), managerPlanInput(t, "production", applicationRouteTestPatch("control.example.com")))
	assert.True(errors.Is(err, ErrInvalid))
	assert.True(strings.Contains(ApplicationRequestMessage(err), "reserved for the Borq server"))
	manager.runtime.platformSettings.Network.ManagedDns[0].Domains = []string{"example.com"}
	_, err = manager.Apply(t.Context(), reviewed.ID)
	assert.True(errors.Is(err, ErrInvalid))
	assert.True(strings.Contains(ApplicationRequestMessage(err), "public routing changed"))
	manager.runtime.platformSettings.Network.Cloudflare = &platform.CloudflareSettings{Exposure: "direct"}
	direct, err := manager.Plan(t.Context(), managerPlanInput(t, "production", applicationRouteTestPatch("example.com")))
	assert.NoErr(err)
	certificateFound := false
	for _, manifest := range direct.Manifests {
		if manifest["kind"] == "Certificate" {
			certificateFound = true
			assert.Equal(manifestText(manifest, "metadata", "labels", "borq.run/managed-dns"), "true")
		}
	}
	assert.True(certificateFound)
}
