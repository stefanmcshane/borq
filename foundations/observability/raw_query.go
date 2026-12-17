package observability

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strconv"
	"time"

	"github.com/grafana/loki/v3/pkg/logql/syntax"
)

// QueryError exposes only a store's HTTP status, never its private diagnostics.
type QueryError struct {
	// StatusCode distinguishes rejected expressions from unavailable stores.
	StatusCode int
}

// Error deliberately omits response bodies, URLs and credentials.
func (failure QueryError) Error() string {
	return fmt.Sprintf("telemetry store returned HTTP %d", failure.StatusCode)
}

// ExpressionInput selects a store and an instant or bounded range evaluation.
type ExpressionInput struct {
	// Language is logql or promql; Query has already been scoped by its owner.
	Language, Query string
	// Start and End bound a range; an instant query evaluates at End.
	Start, End time.Time
	// Instant selects a single evaluation instead of a range.
	Instant bool
	// Step is the evaluation interval for time series, not log line sampling.
	Step time.Duration
	// Limit caps the number of log lines returned across all streams.
	Limit int
}

// ExpressionResult preserves the store's streams, vector, matrix or scalar shape.
type ExpressionResult struct {
	// ResultType determines the native JSON shape of Result.
	ResultType string `json:"resultType"`
	// Result retains labels, timestamps and string values without rounding them.
	Result json.RawMessage `json:"result"`
	// Warnings and Infos carry successful query annotations from the store.
	Warnings []string `json:"warnings,omitempty"`
	Infos    []string `json:"infos,omitempty"`
}

// Evaluate executes a scoped expression using the same private transport and
// response-size and timeout limits as the predefined telemetry queries.
func (client Client) Evaluate(ctx context.Context, input ExpressionInput) (ExpressionResult, error) {
	base, path := client.PrometheusUrl, "/api/v1/"
	if input.Language == "logql" {
		base, path = client.LokiUrl, "/loki/api/v1/"
		if input.Instant {
			expression, err := syntax.ParseExpr(input.Query)
			if err != nil {
				return ExpressionResult{}, QueryError{StatusCode: 400}
			}
			if _, stream := expression.(syntax.LogSelectorExpr); stream {
				return ExpressionResult{}, QueryError{StatusCode: 400}
			}
		}
	} else if input.Language != "promql" {
		return ExpressionResult{}, fmt.Errorf("unsupported query language")
	}
	parameters := url.Values{"query": {input.Query}}
	if input.Instant {
		path += "query"
		parameters.Set("time", input.End.UTC().Format(time.RFC3339Nano))
	} else {
		path += "query_range"
		parameters.Set("start", input.Start.UTC().Format(time.RFC3339Nano))
		parameters.Set("end", input.End.UTC().Format(time.RFC3339Nano))
		parameters.Set("step", strconv.FormatFloat(input.Step.Seconds(), 'f', -1, 64))
	}
	if input.Language == "logql" {
		parameters.Set("limit", strconv.Itoa(input.Limit))
		parameters.Set("direction", "backward")
	}
	var response struct {
		Status   string           `json:"status"`
		Data     ExpressionResult `json:"data"`
		Warnings []string         `json:"warnings"`
		Infos    []string         `json:"infos"`
	}
	if err := client.query(ctx, base, path, parameters, &response); err != nil {
		return ExpressionResult{}, err
	}
	if response.Status != "success" || !json.Valid(response.Data.Result) {
		return ExpressionResult{}, fmt.Errorf("invalid telemetry query result")
	}
	switch response.Data.ResultType {
	case "streams", "vector", "matrix", "scalar", "string":
	default:
		return ExpressionResult{}, fmt.Errorf("unsupported telemetry result type")
	}
	response.Data.Warnings, response.Data.Infos = response.Warnings, response.Infos
	return response.Data, nil
}
