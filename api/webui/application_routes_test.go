package webui

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/matryer/is"
	"github.com/stefanmcshane/borq/api/appapi"
)

// TestApplicationFullDomainFields preserves exact full hostnames through form,
// YAML and plan submissions without deriving a hostname from a selected suffix.
func TestApplicationFullDomainFields(t *testing.T) {
	for _, hostname := range []string{"example.com", "shop.example.com", "nested.shop.other.net"} {
		t.Run(hostname, func(t *testing.T) {
			assert := is.New(t)
			var submitted appapi.Patch
			web, err := NewHandler(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
				if strings.HasSuffix(request.URL.Path, "/route-policy") {
					assert.Equal(request.URL.Query().Get("application"), "webnginx")
					_ = json.NewEncoder(writer).Encode(appapi.ApplicationRoutePolicy{CertificateIssuer: "space-issuer", Domains: []string{}, Hosts: []string{"example.com", "*.example.com"}})
					return
				}
				if request.Method == http.MethodGet && request.URL.Path == "/api/v1/plans/route-plan" {
					_ = json.NewEncoder(writer).Encode(appapi.Plan{ID: "route-plan", Space: appapi.Space{ID: "space-id"}, Configuration: appapi.Configuration{Apps: []appapi.App{{Name: "webnginx", Image: "traefik/whoami", Port: 80}}}})
					return
				}
				if serveActionPageFixture(writer, request) {
					return
				}
				assert.Equal(request.Method, http.MethodPost)
				assert.Equal(request.URL.Path, "/api/v1/organizations/team/spaces/dev/plans")
				assert.NoErr(json.NewDecoder(request.Body).Decode(&submitted))
				_, _ = writer.Write([]byte(`{"id":"route-plan"}`))
			}))
			assert.NoErr(err)
			form := url.Values{"organization": {"team"}, "space": {"dev"}, "name": {"webnginx"}, "image": {"traefik/whoami"}, "port": {"80"}, "replicas": {"1"}, "format": {"fields"}, "ingressFields": {"on"}, "ingressName": {"public"}, "ingressHost": {hostname}, "ingressPath": {"/"}}
			editor := decodeView[applicationEditorData](t, postApplicationEditor(web, form), "application-editor")
			assert.Equal(editor.Draft.Ingresses[0].Host, hostname)
			assert.Equal(editor.Ingresses[0].Route.Host, hostname)
			assert.Equal(editor.RoutePolicy.Hosts, []string{"example.com", "*.example.com"})
			form.Set("action", "plan-app")
			decodeView[pageData](t, postForm(web, form), "workspace")
			assert.Equal((*(*submitted.Apps)[0].Ingresses)[0].Host, hostname)
			assert.Equal(*(*submitted.Apps)[0].Port, 80)
		})
	}
}

// TestApplicationDomainSetupGuidance carries an API hostname assessment into the
// editor without hiding or rewriting a manually managed hostname.
func TestApplicationDomainSetupGuidance(t *testing.T) {
	assert := is.New(t)
	hostname, target, recordType := "example.com", "8.8.8.8", "A"
	verificationName, verificationValue := "_borq-verification.example.com", "space-bound-proof"
	assessment := appapi.ApplicationDomainStatus{Hostname: hostname, Status: "setup_required", Managed: false, Message: "Point this domain at the public load balancer.", Target: &target, RecordType: &recordType, VerificationName: &verificationName, VerificationValue: &verificationValue}
	web, err := NewHandler(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.Method == http.MethodPost && strings.HasSuffix(request.URL.Path, "/plans") {
			writer.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(writer).Encode(appapi.Problem{Message: "Verify this domain before planning.", DomainSetup: &assessment})
			return
		}
		assert.Equal(request.URL.Path, "/api/v1/organizations/team/spaces/dev/route-policy")
		policy := appapi.ApplicationRoutePolicy{CertificateIssuer: "space-issuer", Domains: []string{}, Hosts: []string{}}
		if checked := request.URL.Query().Get("hostname"); checked != "" {
			assert.Equal(checked, hostname)
			policy.Assessment = &assessment
		}
		_ = json.NewEncoder(writer).Encode(policy)
	}))
	assert.NoErr(err)
	form := url.Values{"organization": {"team"}, "space": {"dev"}, "format": {"yaml"}, "configuration": {"name: web\nimage: traefik/whoami\nport: 80\ningresses:\n- name: public\n  host: example.com\n"}}
	response := postApplicationEditor(web, form)
	assert.Equal(response.Code, http.StatusOK)
	editor := decodeView[applicationEditorData](t, response, "application-editor")
	assert.Equal(editor.Draft.Ingresses[0].Host, hostname)
	assert.True(editor.Ingresses[0].Assessment != nil)
	assert.Equal(editor.Ingresses[0].Assessment.Status, appapi.ApplicationDomainStatusStatus("setup_required"))
	assert.Equal(*editor.Ingresses[0].Assessment.Target, target)
	assert.Equal(*editor.Ingresses[0].Assessment.VerificationValue, verificationValue)
	fields := applicationEditorFields(t, response.Body.String())
	assert.Equal(fields.Get("ingressHost"), hostname)
	assert.True(!fields.Has("ingressSubdomain"))
	response = postApplicationEditor(web, fields)
	assert.Equal(response.Code, http.StatusOK)
	fields.Set("action", "plan-app")
	response = postForm(web, fields)
	assert.Equal(response.Code, http.StatusBadRequest)
	var problem appapi.Problem
	assert.NoErr(json.NewDecoder(response.Body).Decode(&problem))
	assert.True(problem.DomainSetup != nil)
	assert.Equal(*problem.DomainSetup.VerificationValue, verificationValue)
}

// TestApplicationRoutePolicyUnavailable keeps full hostname drafts editable
// while exposing the unavailable setup check instead of silently rewriting them.
func TestApplicationRoutePolicyUnavailable(t *testing.T) {
	assert := is.New(t)
	web, err := NewHandler(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		assert.Equal(request.URL.Path, "/api/v1/organizations/team/spaces/dev/route-policy")
		writer.WriteHeader(http.StatusBadGateway)
		_, _ = writer.Write([]byte(`{"message":"Cluster is temporarily unreachable."}`))
	}))
	assert.NoErr(err)
	form := url.Values{"organization": {"team"}, "space": {"dev"}, "format": {"fields"}, "name": {"webnginx"}, "image": {"traefik/whoami"}, "port": {"80"}, "replicas": {"1"}, "ingressFields": {"on"}, "ingressName": {"public"}, "ingressHost": {"example.com"}, "ingressPath": {"/"}}
	response := postApplicationEditor(web, form)
	assert.Equal(response.Code, http.StatusOK)
	editor := decodeView[applicationEditorData](t, response, "application-editor")
	assert.Equal(editor.Draft.Ingresses[0].Host, "example.com")
	assert.True(strings.Contains(editor.RoutePolicyError, "Cluster is temporarily unreachable"))
}
