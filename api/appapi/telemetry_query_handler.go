package appapi

import (
	"errors"
	"net/http"

	"github.com/stefanmcshane/borq/business/server/apps"
)

// QuerySpaceLogs evaluates LogQL under the same space permission as log browsing.
func (server handler) QuerySpaceLogs(writer http.ResponseWriter, request *http.Request, organization OrganizationPath, space SpacePath) {
	server.querySpaceTelemetry(writer, request, organization, space, "logql")
}

// QuerySpaceMetrics evaluates PromQL without exposing other spaces' series.
func (server handler) QuerySpaceMetrics(writer http.ResponseWriter, request *http.Request, organization OrganizationPath, space SpacePath) {
	server.querySpaceTelemetry(writer, request, organization, space, "promql")
}

func (server handler) querySpaceTelemetry(writer http.ResponseWriter, request *http.Request, organization, space, language string) {
	writer.Header().Set("Cache-Control", "no-store")
	var body TelemetryQuery
	if !server.decodeBody(writer, request, "TelemetryQuery", &body) {
		return
	}
	input := apps.TelemetryQueryInput{Organization: organization, Space: space, Language: language, Query: body.Query}
	if body.Instant != nil {
		input.Instant = *body.Instant
	}
	if body.Start != nil {
		input.Start = *body.Start
	}
	if body.End != nil {
		input.End = *body.End
	}
	if body.StepSeconds != nil {
		input.StepSeconds = *body.StepSeconds
	}
	if body.Limit != nil {
		input.Limit = *body.Limit
	}
	result, err := server.manager.QuerySpaceTelemetry(request.Context(), input)
	if errors.Is(err, apps.ErrInvalid) {
		writeProblem(writer, http.StatusBadRequest, err.Error())
		return
	}
	respond[TelemetryQueryResult](writer, http.StatusOK, result, err)
}
