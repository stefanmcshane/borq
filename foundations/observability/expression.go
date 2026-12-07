package observability

import (
	"fmt"

	"github.com/grafana/loki/v3/pkg/logql/syntax"
	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/promql/parser"
)

// ScopeExpression adds mandatory cluster and namespace matchers to every data
// selector, including selectors nested in joins, subqueries and aggregations.
func ScopeExpression(query, language, cluster, namespace string) (string, error) {
	matchers := []*labels.Matcher{
		labels.MustNewMatcher(labels.MatchEqual, "borq_cluster", cluster),
		labels.MustNewMatcher(labels.MatchEqual, "namespace", namespace),
	}
	switch language {
	case "logql":
		expression, err := syntax.ParseExprWithoutValidation(query)
		if err != nil || expression == nil {
			return "", fmt.Errorf("invalid LogQL expression: %v", err)
		}
		expression.Walk(func(node syntax.Expr) bool {
			if selector, ok := node.(*syntax.MatchersExpr); ok {
				selector.AppendMatchers(matchers)
			}
			return true
		})
		// Validate after scoping so {} and match-all selectors become valid too.
		if _, err := syntax.ParseExpr(expression.String()); err != nil {
			return "", fmt.Errorf("invalid LogQL expression: %w", err)
		}
		return expression.String(), nil
	case "promql":
		expression, err := parser.ParseExpr(query)
		if err != nil {
			return "", fmt.Errorf("invalid PromQL expression: %w", err)
		}
		parser.Inspect(expression, func(node parser.Node, _ []parser.Node) error {
			if selector, ok := node.(*parser.VectorSelector); ok {
				selector.LabelMatchers = append(selector.LabelMatchers, matchers...)
			}
			// info() performs an implicit lookup of additional series that is not
			// represented by a vector selector in the parsed expression.
			if call, ok := node.(*parser.Call); ok && call.Func.Name == "info" {
				err = fmt.Errorf("PromQL info() is not supported in scoped queries")
			}
			return nil
		})
		if err != nil {
			return "", err
		}
		return expression.String(), nil
	default:
		return "", fmt.Errorf("unsupported query language")
	}
}
