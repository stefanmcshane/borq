package webui

import (
	"encoding/json"
	"net/http"
	"net/url"

	"github.com/stefanmcshane/borq/api/appapi"
)

func (web handler) telemetryQuery(writer http.ResponseWriter, request *http.Request) {
	var input struct {
		Organization string                `json:"organization"`
		Space        string                `json:"space"`
		Kind         string                `json:"kind"`
		Query        appapi.TelemetryQuery `json:"query"`
	}
	decoder := json.NewDecoder(http.MaxBytesReader(writer, request.Body, 64<<10))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&input); err != nil || input.Organization == "" || input.Space == "" || (input.Kind != "logs" && input.Kind != "metrics") {
		web.problem(writer, request, apiProblem{status: http.StatusBadRequest, message: "Provide an organization, space, query and kind (logs or metrics)."})
		return
	}
	if input.Query.Start != nil {
		*input.Query.Start = input.Query.Start.UTC()
	}
	if input.Query.End != nil {
		*input.Query.End = input.Query.End.UTC()
	}
	path := "/api/v1/organizations/" + url.PathEscape(input.Organization) + "/spaces/" + url.PathEscape(input.Space) + "/" + input.Kind + "/query"
	result, err := requestApi[appapi.TelemetryQueryResult](request.Context(), web.api, http.MethodPost, path, input.Query)
	if err != nil {
		web.problem(writer, request, err)
		return
	}
	web.respond(writer, request, "telemetry-query", result, http.StatusOK)
}
