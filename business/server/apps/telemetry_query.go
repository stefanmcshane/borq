package apps

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/stefanmcshane/borq/foundations/observability"
)

// TelemetryQueryInput is a raw expression evaluated inside one saved space.
type TelemetryQueryInput struct {
	// Organization and Space select the authorized resource scope.
	Organization, Space string
	// Language selects logql or promql; Query is the user expression.
	Language, Query string
	// Start and End are optional UTC bounds; defaults are the last hour.
	Start, End time.Time
	// Instant evaluates at End and does not accept Start or StepSeconds.
	Instant bool
	// StepSeconds is the range evaluation interval, defaulting to 30 seconds.
	StepSeconds int
	// Limit bounds log lines, defaulting to 200 with a maximum of 1000.
	Limit int
}

// QuerySpaceTelemetry enforces saved cluster and namespace identity on every
// selector before allowing a raw query to reach either shared telemetry store.
func (manager Manager) QuerySpaceTelemetry(ctx context.Context, input TelemetryQueryInput) (observability.ExpressionResult, error) {
	space, err := manager.GetSpace(ctx, input.Organization, input.Space)
	if err != nil {
		return observability.ExpressionResult{}, err
	}
	if strings.TrimSpace(input.Query) == "" || len(input.Query) > 16384 || input.Limit < 0 || input.Limit > 1000 || input.StepSeconds < 0 || input.StepSeconds > 86400 {
		return observability.ExpressionResult{}, fmt.Errorf("%w: invalid query or query limits", ErrInvalid)
	}
	if input.Instant && (!input.Start.IsZero() || input.StepSeconds != 0) {
		return observability.ExpressionResult{}, fmt.Errorf("%w: instant queries do not accept start or stepSeconds", ErrInvalid)
	}
	if input.End.IsZero() {
		input.End = time.Now().UTC()
	}
	if input.Start.IsZero() {
		input.Start = input.End.Add(-time.Hour)
	}
	if input.End.After(time.Now().Add(time.Minute)) || input.Start.Before(time.Unix(0, 0)) || input.Start.After(input.End) || input.End.Sub(input.Start) > 31*24*time.Hour {
		return observability.ExpressionResult{}, fmt.Errorf("%w: query window must span at most 31 days and end no more than one minute in the future", ErrInvalid)
	}
	if input.StepSeconds == 0 {
		input.StepSeconds = max(30, int((input.End.Sub(input.Start)+10999*time.Second)/(11000*time.Second)))
	}
	step := time.Duration(input.StepSeconds) * time.Second
	if !input.Instant && input.End.Sub(input.Start)/step > 11000 {
		return observability.ExpressionResult{}, fmt.Errorf("%w: query exceeds 11000 evaluation intervals; increase stepSeconds", ErrInvalid)
	}
	if input.Limit == 0 {
		input.Limit = 200
	}
	query, err := observability.ScopeExpression(input.Query, input.Language, stableId(input.Organization+"/"+space.Cluster), space.Namespace)
	if err != nil {
		return observability.ExpressionResult{}, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	if input.Language == "logql" && manager.runtime.observability.LokiUrl == "" || input.Language == "promql" && manager.runtime.observability.PrometheusUrl == "" {
		return observability.ExpressionResult{}, ErrTelemetryUnavailable
	}
	result, err := manager.runtime.observability.Evaluate(ctx, observability.ExpressionInput{Language: input.Language, Query: query, Start: input.Start, End: input.End, Instant: input.Instant, Step: step, Limit: input.Limit})
	if err != nil {
		var queryError observability.QueryError
		if errors.As(err, &queryError) && (queryError.StatusCode == 400 || queryError.StatusCode == 422) {
			return observability.ExpressionResult{}, fmt.Errorf("%w: query rejected; check expression, instant/range mode and store query limits", ErrInvalid)
		}
		return observability.ExpressionResult{}, fmt.Errorf("%w: %v", ErrTelemetryUnavailable, err)
	}
	return result, nil
}
