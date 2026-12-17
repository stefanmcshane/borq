package appapi

import "net/http"

// GetApplicationRoutePolicy exposes hostname suggestions and optional setup guidance.
func (server handler) GetApplicationRoutePolicy(writer http.ResponseWriter, request *http.Request, organization OrganizationPath, space SpacePath, params GetApplicationRoutePolicyParams) {
	application := ""
	if params.Application != nil {
		application = *params.Application
	}
	policy, err := server.manager.GetApplicationRoutePolicy(request.Context(), organization, space, application)
	if err == nil && params.Hostname != nil {
		assessment, assessmentErr := server.manager.GetApplicationDomainStatus(request.Context(), organization, space, application, *params.Hostname)
		policy.Assessment, err = &assessment, assessmentErr // Omission distinguishes suggestions from an explicit hostname check.
	}
	respond[ApplicationRoutePolicy](writer, http.StatusOK, policy, err)
}
