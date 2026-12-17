package platform

import (
	"encoding/json"
	"regexp"
	"strings"
	"testing"

	"github.com/matryer/is"
)

// TestManagedDnsEmptyRoundTrip keeps an explicit no-managed-DNS configuration
// from regaining legacy provider authority after settings are persisted.
func TestManagedDnsEmptyRoundTrip(t *testing.T) {
	assert := is.New(t)
	for _, domains := range [][]ManagedDnsEntry{nil, {}} {
		settings := NetworkSettings{ManagementHostname: "borq.manual.test", ManagedDns: domains,
			Cloudflare: &CloudflareSettings{WildcardDomain: "legacy.example.test", ZoneID: strings.Repeat("a", 32)}}
		encoded, err := json.Marshal(settings)
		assert.NoErr(err)
		var restored NetworkSettings
		assert.NoErr(json.Unmarshal(encoded, &restored))
		assert.Equal(restored.ManagedDns == nil, settings.ManagedDns == nil)
		assert.Equal(len(restored.ManagedDnsEntries()), len(settings.ManagedDnsEntries()))
	}
}

// TestManagedDnsSettings owns exact-name and wildcard configuration, including
// an externally managed Borq hostname and ambiguous provider assignments.
func TestManagedDnsSettings(t *testing.T) {
	for name, test := range map[string]struct {
		change  func(*NetworkSettings)
		problem string
	}{
		"managed hostname":             {func(settings *NetworkSettings) {}, ""},
		"external management hostname": {func(settings *NetworkSettings) { settings.ManagementHostname = "borq.external.test" }, ""},
		"wildcard management hostname": {func(settings *NetworkSettings) { settings.ManagementHostname = "*.example.test" }, "one exact"},
		"missing management hostname":  {func(settings *NetworkSettings) { settings.ManagementHostname = "" }, "managementHostname is required"},
		"duplicate entry": {func(settings *NetworkSettings) {
			settings.ManagedDns = append(settings.ManagedDns, settings.ManagedDns[0])
		}, "duplicate managed DNS"},
		"overlapping connection": {func(settings *NetworkSettings) {
			entry := settings.ManagedDns[0]
			entry.Name = "other"
			entry.CredentialsRef = ""
			entry.Domains = []string{"shop.example.test"}
			settings.ManagedDns = append(settings.ManagedDns, entry)
		}, "overlap"},
		"unsupported provider":         {func(settings *NetworkSettings) { settings.ManagedDns[0].Provider = "unsupported" }, "unsupported provider"},
		"invalid credential reference": {func(settings *NetworkSettings) { settings.ManagedDns[0].CredentialsRef = "somebody-elses-secret" }, "credentialsRef"},
		"token and reference":          {func(settings *NetworkSettings) { settings.ManagedDns[0].ApiToken = "private-token" }, "not both"},
		"invalid wildcard":             {func(settings *NetworkSettings) { settings.ManagedDns[0].Domains = []string{"foo.*.example.test"} }, "invalid or duplicate domain"},
		"ignored legacy token":         {func(settings *NetworkSettings) { settings.Cloudflare = &CloudflareSettings{ApiToken: "private-token"} }, "put apiToken on its DNS entry"},
	} {
		t.Run(name, func(t *testing.T) {
			assert := is.New(t)
			input := managedDnsTestSettings()
			test.change(&input)
			_, err := NormalizeNetworkSettings(input, "management")
			if test.problem == "" {
				assert.NoErr(err)
				return
			}
			assert.True(err != nil && strings.Contains(err.Error(), test.problem))
		})
	}
	assert := is.New(t)
	input := managedDnsTestSettings()
	input.ManagedDns[0].Domains[0] = " Example.Test. "
	normalized, err := NormalizeNetworkSettings(input, "management")
	assert.NoErr(err)
	assert.Equal(normalized.ManagedDns[0].Domains[0], "example.test")
	assert.Equal(input.ManagedDns[0].Domains[0], " Example.Test. ")
	assert.Equal(normalized.Cloudflare.ExposureMode(), "direct")
	assert.Equal(ManagementPublicHostname(Settings{Network: normalized, BorqPublicURL: "https://old.example.test"}), "borq.example.test")
}

// TestManagedDnsMatch owns wildcard boundaries: a wildcard does not grant its
// apex or deeper descendants, and exact names grant no descendants.
func TestManagedDnsMatch(t *testing.T) {
	assert := is.New(t)
	settings := managedDnsTestSettings()
	for hostname, wanted := range map[string]bool{"example.test": true, "shop.example.test": true, "nested.shop.example.test": false, "notexample.test": false, "unrelated.test": false} {
		entry, found := settings.ManagedDnsForHost(hostname)
		assert.Equal(found, wanted)
		if wanted {
			assert.Equal(entry.Name, "primary")
		}
	}
	assert.True(!ManagedDnsDomainMatches("*.example.test", "example.test"))
	assert.True(!ManagedDnsDomainMatches("example.test", "shop.example.test"))
}

// TestManagedDnsControllerValues owns isolation of controller scope and provider
// credentials when connections include exact names in the same provider zone.
func TestManagedDnsControllerValues(t *testing.T) {
	assert := is.New(t)
	network := managedDnsTestSettings()
	entry := network.ManagedDns[0]
	entry.Name, entry.CredentialsRef, entry.Domains = "other", "borq-managed-dns-other", []string{"other.test"}
	network.ManagedDns = append(network.ManagedDns, entry)
	settings := Settings{Profile: "dev", Namespace: ManagementNamespace, Network: network}
	count := 0
	for _, definition := range managementServiceCatalog(settings, false) {
		if !isExternalDnsComponent(definition) {
			continue
		}
		count++
		values, err := renderComponentValues(definition, valuesInput{Settings: settings, NetworkOwner: "borq-installation"})
		assert.NoErr(err)
		args := values["extraArgs"].(map[string]any)
		pattern, err := regexp.Compile(args["regex-domain-filter"].(string))
		assert.NoErr(err)
		if definition.Name == "external-dns-primary" {
			assert.True(pattern.MatchString("example.test"))
			assert.True(pattern.MatchString("shop.example.test"))
			assert.True(!pattern.MatchString("deep.shop.example.test"))
			assert.True(!pattern.MatchString("other.test"))
		} else {
			assert.True(pattern.MatchString("other.test"))
			assert.True(!pattern.MatchString("shop.other.test"))
		}
		environment := values["env"].([]any)[0].(map[string]any)
		secret := environment["valueFrom"].(map[string]any)["secretKeyRef"].(map[string]any)
		assert.Equal(secret["name"], "borq-managed-dns-"+strings.TrimPrefix(definition.Name, "external-dns-"))
	}
	assert.Equal(count, 2)
}

// TestManagedDnsCertificateSelection owns the distinction between DNS01 for
// managed names and HTTP01 for manual names, including a wildcard's bare apex.
func TestManagedDnsCertificateSelection(t *testing.T) {
	assert := is.New(t)
	network := managedDnsTestSettings()
	network.ManagedDns[0].Domains = []string{"*.example.test"}
	issuer := managedDnsIssuer(network)
	for _, test := range []struct {
		hostname       string
		managed, dns01 bool
	}{
		{"shop.example.test", true, true},
		{"example.test", false, false},
		{"deep.shop.example.test", false, false},
		{"external.test", false, false},
	} {
		labels := map[string]string{}
		if test.managed {
			labels["borq.run/managed-dns"] = "true"
		}
		policy := applicationRoutePolicy(*issuer, labels)
		solver, found := applicationRouteSolver(policy, test.hostname)
		assert.True(found)
		assert.Equal(solver.DNS01 != nil, test.dns01)
		assert.NoErr(ValidateApplicationCertificateHost(applicationRoutePolicy(*issuer, nil), test.hostname, test.managed))
	}
	issuer.Spec.ACME.Solvers = issuer.Spec.ACME.Solvers[:1]
	policy := applicationRoutePolicy(*issuer, nil)
	assert.NoErr(ValidateApplicationCertificateHost(policy, "shop.example.test", true))
	assert.True(ValidateApplicationCertificateHost(policy, "shop.example.test", false) != nil)
	assert.True(ValidateApplicationCertificateHost(policy, "*.example.test", true) != nil)
}

// TestManagedDnsTunnelIdentity keeps retries and teardown on the tunnel's
// selected credential when managed DNS connections share a provider zone.
func TestManagedDnsTunnelIdentity(t *testing.T) {
	assert := is.New(t)
	network := managedDnsTestSettings()
	primary := network.ManagedDns[0]
	other := primary
	other.Name, other.Domains = "other", []string{"another.test"}
	network.ManagedDns = []ManagedDnsEntry{other, primary}
	entry, err := managementTunnelEntry(network, "", "")
	assert.NoErr(err)
	assert.Equal(entry.Name, "primary")
	entry, err = managementTunnelEntry(network, primary.ZoneID, "")
	assert.NoErr(err)
	assert.Equal(entry.Name, "primary")

	network.ManagementHostname = "borq.external.test"
	entry, err = managementTunnelEntry(network, primary.ZoneID, primary.Name)
	assert.NoErr(err)
	assert.Equal(entry.Name, "primary")
	_, err = managementTunnelEntry(network, primary.ZoneID, "")
	assert.True(err != nil && strings.Contains(err.Error(), "matches multiple DNS connections"))
	_, err = managementTunnelEntry(network, strings.Repeat("c", 32), primary.Name)
	assert.True(err != nil && strings.Contains(err.Error(), "migration is required"))

	network.ManagedDns[0].ZoneID = strings.Repeat("b", 32)
	entry, err = managementTunnelEntry(network, primary.ZoneID, "")
	assert.NoErr(err)
	assert.Equal(entry.Name, "primary")
}

func managedDnsTestSettings() NetworkSettings {
	return NetworkSettings{ManagementHostname: "borq.example.test", ManagedDns: []ManagedDnsEntry{{Name: "primary", Provider: "cloudflare", ZoneID: strings.Repeat("a", 32), CredentialsRef: "borq-managed-dns-primary", Domains: []string{"example.test", "*.example.test"}}}}
}
