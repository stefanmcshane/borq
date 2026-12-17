package webui

import (
	"net/http"
	"net/url"

	"github.com/stefanmcshane/borq/api/appapi"
)

func (web handler) applicationRoutePolicy(request *http.Request, organization, space, application, hostname string) (appapi.ApplicationRoutePolicy, error) {
	query := url.Values{}
	if application != "" {
		query.Set("application", application)
	}
	if hostname != "" {
		query.Set("hostname", hostname)
	}
	path := spacePath(organization, space) + "/route-policy"
	if len(query) != 0 {
		path += "?" + query.Encode()
	}
	return requestApi[appapi.ApplicationRoutePolicy](request.Context(), web.api, http.MethodGet, path, nil)
}

func (web handler) loadApplicationRoutePolicy(request *http.Request, editor *applicationEditorData) {
	if editor.Organization == "" || editor.Space == "" {
		return
	}
	policy, err := web.applicationRoutePolicy(request, editor.Organization, editor.Space, editor.Draft.Name, "")
	if err != nil {
		editor.RoutePolicyError = "Public route settings could not be loaded: " + err.Error()
		return
	}
	editor.RoutePolicy = policy
	for index := range editor.Ingresses {
		route := &editor.Ingresses[index]
		if route.Route.Host == "" {
			continue
		}
		checked, err := web.applicationRoutePolicy(request, editor.Organization, editor.Space, editor.Draft.Name, route.Route.Host)
		if err != nil {
			route.HostError = "Domain setup could not be checked: " + err.Error()
			continue
		}
		route.Assessment = checked.Assessment
	}
}
