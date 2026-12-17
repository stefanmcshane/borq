package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/spf13/cobra"
	"github.com/stefanmcshane/borq/api/appapi"
)

type telemetryOptions struct {
	scope         applicationScope
	instant       bool
	history, step time.Duration
	end           string
	limit         int
}

func newTelemetryCommand(kind string) *cobra.Command {
	options := telemetryOptions{}
	language := "LogQL"
	if kind == "metrics" {
		language = "PromQL"
	}
	group := &cobra.Command{Use: kind, Short: "Query space " + kind + "."}
	command := &cobra.Command{Use: "query EXPRESSION", Short: "Evaluate raw " + language + " within the selected space and print JSON.", Args: cobra.ExactArgs(1),
		RunE: func(command *cobra.Command, arguments []string) error {
			return executeTelemetryQuery(command, kind, arguments[0], options)
		},
	}
	addApplicationServerFlag(command, &options.scope)
	command.Flags().StringVar(&options.scope.organization, "organization", "", "Organization owning the space.")
	command.Flags().StringVar(&options.scope.space, "space", "", "Space whose telemetry to query.")
	command.Flags().BoolVar(&options.instant, "instant", false, "Evaluate once; use for LogQL count_over_time totals.")
	command.Flags().DurationVar(&options.history, "since", time.Hour, "Range history, e.g. 1h or 168h; maximum 744h. Omit with --instant.")
	command.Flags().StringVar(&options.end, "end", "", "RFC3339 evaluation time or range end; default now.")
	command.Flags().DurationVar(&options.step, "step", 0, "Range evaluation interval in whole seconds; default chosen from the range.")
	command.Flags().IntVar(&options.limit, "limit", 200, "Maximum returned log lines, from 1 to 1000; does not cap numeric totals.")
	group.AddCommand(command)
	return group
}

func executeTelemetryQuery(command *cobra.Command, kind, expression string, options telemetryOptions) error {
	if err := validateApplicationScope(options.scope); err != nil {
		return err
	}
	if options.limit < 1 || options.limit > 1000 || options.history <= 0 || options.history > 31*24*time.Hour || options.step < 0 || options.step > 24*time.Hour || options.step%time.Second != 0 {
		return errors.New("provide a positive --since up to 744h, --limit from 1 to 1000, and --step in whole seconds up to 24h")
	}
	if options.instant && (command.Flags().Changed("since") || command.Flags().Changed("step")) {
		return errors.New("--instant cannot be combined with --since or --step; put the lookback interval in the expression")
	}
	end := time.Now().UTC()
	if options.end != "" {
		var err error
		end, err = time.Parse(time.RFC3339Nano, options.end)
		if err != nil {
			return fmt.Errorf("parse --end: %w", err)
		}
		end = end.UTC()
	}
	// Generated optional fields require pointers to preserve explicit values.
	body := appapi.TelemetryQuery{Query: expression, Instant: &options.instant, End: &end, Limit: &options.limit}
	if !options.instant {
		start := end.Add(-options.history)
		body.Start = &start
		if options.step > 0 {
			seconds := int(options.step.Seconds())
			body.StepSeconds = &seconds
		}
	}
	client, err := applicationClient(options.scope.server)
	if err != nil {
		return err
	}
	var response *appapi.TelemetryQueryResult
	if kind == "logs" {
		result, err := client.QuerySpaceLogsWithResponse(command.Context(), options.scope.organization, options.scope.space, body)
		if err != nil {
			return err
		}
		if result.JSON200 == nil {
			return applicationFailure(result.StatusCode(), result.Body)
		}
		response = result.JSON200
	} else {
		result, err := client.QuerySpaceMetricsWithResponse(command.Context(), options.scope.organization, options.scope.space, body)
		if err != nil {
			return err
		}
		if result.JSON200 == nil {
			return applicationFailure(result.StatusCode(), result.Body)
		}
		response = result.JSON200
	}
	encoder := json.NewEncoder(command.OutOrStdout())
	encoder.SetIndent("", "  ")
	return encoder.Encode(response)
}
