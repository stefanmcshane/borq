package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/matryer/is"
)

// TestNetworkSettingsFile keeps credentials and unknown fields out of the mounted public settings file.
func TestNetworkSettingsFile(t *testing.T) {
	assert := is.New(t)
	path := filepath.Join(t.TempDir(), "network.json")
	for _, value := range []string{`{"tailscale":{},"apiToken":"private-value"}`, `{} {}`, `{}`, `null`, strings.Repeat(" ", 64*1024+1)} {
		assert.NoErr(os.WriteFile(path, []byte(value), 0600))
		_, err := readNetworkSettings(path, "management")
		assert.True(err != nil)
		assert.True(!strings.Contains(err.Error(), "private-value"))
	}
	assert.NoErr(os.WriteFile(path, []byte(`{"tailscale":{}}`), 0600))
	settings, err := readNetworkSettings(path, "management")
	assert.NoErr(err)
	assert.True(settings.Tailscale != nil && settings.Cloudflare == nil)
}

// TestManagedDnsYaml preserves independent provider entries and exact hostnames
// across the CLI's YAML-to-OpenAPI boundary, including manual management DNS.
func TestManagedDnsYaml(t *testing.T) {
	assert := is.New(t)
	path := filepath.Join(t.TempDir(), "management.yaml")
	body := `network:
  managementHostname: borq.manual.example
  managedDns:
    - name: first
      provider: cloudflare
      zoneId: '11111111111111111111111111111111'
      apiToken: first-private-token
      domains: [example.com, '*.example.com']
    - name: second
      provider: cloudflare
      zoneId: '22222222222222222222222222222222'
      credentialsRef: borq-managed-dns-second
      domains: [another.net]
`
	assert.NoErr(os.WriteFile(path, []byte(body), 0600))
	configuration, err := readManagementConfiguration(path, "")
	assert.NoErr(err)
	assert.True(configuration.Network != nil && configuration.Network.ManagedDNS != nil)
	assert.Equal(*configuration.Network.ManagementHostname, "borq.manual.example")
	entries := *configuration.Network.ManagedDNS
	assert.Equal(len(entries), 2)
	assert.Equal(entries[0].Domains, []string{"example.com", "*.example.com"})
	assert.Equal(*entries[0].APIToken, "first-private-token")
	assert.Equal(*entries[1].CredentialsRef, "borq-managed-dns-second")
}

func TestNetworkExposureYaml(t *testing.T) {
	for _, mode := range []string{"tunnel", "direct"} {
		t.Run(mode, func(t *testing.T) {
			assert := is.New(t)
			path := filepath.Join(t.TempDir(), "management.yaml")
			body := "network:\n  cloudflare:\n    exposure: " + mode + "\n    wildcardDomain: '*.prod-test.borq.io'\n    zoneId: '11111111111111111111111111111111'\n    acmeEmail: admin@example.com\n"
			if mode == "direct" {
				body += "    directTarget: public-lb.example.net\n"
			}
			assert.NoErr(os.WriteFile(path, []byte(body), 0600))
			configuration, err := readManagementConfiguration(path, "")
			assert.NoErr(err)
			assert.True(configuration.Network != nil && configuration.Network.Cloudflare != nil)
			assert.Equal(string(*configuration.Network.Cloudflare.Exposure), mode)
			if mode == "direct" {
				assert.Equal(*configuration.Network.Cloudflare.DirectTarget, "public-lb.example.net")
			}
			assert.NoErr(os.WriteFile(path, []byte(strings.Replace(body, "exposure: "+mode, "exposure: wrong", 1)), 0600))
			_, err = readManagementConfiguration(path, "")
			assert.True(err != nil && strings.Contains(err.Error(), "configuration does not match"))
		})
	}
}
