package observability

import (
	"testing"

	"github.com/grafana/loki/v3/pkg/logql/syntax"
	"github.com/matryer/is"
	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/promql/parser"
)

// TestScopedExpression owns authorization scoping of every data selector,
// including hostile matchers, nested expressions and literal query-like text.
func TestScopedExpression(t *testing.T) {
	for _, test := range []struct {
		language, query string
		selectors       int
	}{
		{"logql", `{borq_app="web"} | json | msg="syllabus.print"`, 1},
		{"logql", `sum(count_over_time({} | json | msg="http.request.finished" | route="GET /api/syllabus" | status=200 | __error__="" [168h]))`, 1},
		{"logql", `sum(count_over_time({namespace=~".*"}[1h])) or sum(count_over_time({borq_cluster!="own"}[1h]))`, 2},
		{"logql", "{namespace=\"other\"} |= `{} {namespace=\"private\"}`", 1},
		{"logql", `label_replace(sum(rate({namespace="foreign"}[5m])), "namespace", "changed", "pod", ".*")`, 1},
		{"promql", `sum(rate(container_cpu_usage_seconds_total[5m]))`, 1},
		{"promql", `left{namespace=~".*"} / on(pod) group_left right{borq_cluster="foreign"}`, 2},
		{"promql", `sum_over_time((sum(rate(cpu[5m])) + sum(memory))[1h:5m])`, 2},
		{"promql", `label_replace(up, "namespace", "foreign", "pod", ".*") or absent(missing)`, 2},
		{"promql", `up offset 1h or memory @ 1790812800`, 2},
		{"promql", "up # {namespace=\"foreign\"}\n or down", 2},
		{"promql", `vector(42)`, 0},
	} {
		t.Run(test.language+"/"+test.query, func(t *testing.T) {
			assert := is.New(t)
			query, err := ScopeExpression(test.query, test.language, "own-cluster", "own-namespace")
			assert.NoErr(err)
			count := 0
			check := func(matchers []*labels.Matcher) {
				count++
				cluster, namespace := false, false
				for _, matcher := range matchers {
					cluster = cluster || matcher.Type == labels.MatchEqual && matcher.Name == "borq_cluster" && matcher.Value == "own-cluster"
					namespace = namespace || matcher.Type == labels.MatchEqual && matcher.Name == "namespace" && matcher.Value == "own-namespace"
				}
				assert.True(cluster && namespace)
			}
			if test.language == "logql" {
				expression, err := syntax.ParseExpr(query)
				assert.NoErr(err)
				expression.Walk(func(node syntax.Expr) bool {
					if selector, ok := node.(*syntax.MatchersExpr); ok {
						check(selector.Matchers())
					}
					return true
				})
			} else {
				expression, err := parser.ParseExpr(query)
				assert.NoErr(err)
				parser.Inspect(expression, func(node parser.Node, _ []parser.Node) error {
					if selector, ok := node.(*parser.VectorSelector); ok {
						check(selector.LabelMatchers)
					}
					return nil
				})
			}
			assert.Equal(count, test.selectors)
		})
	}
}

// TestScopedExpressionRejectsInvalid ensures malformed expressions never reach a store.
func TestScopedExpressionRejectsInvalid(t *testing.T) {
	for _, test := range []struct{ language, query string }{
		{"sql", "select *"}, {"logql", ""}, {"logql", `{foo="bar"} | invalid_stage`},
		{"promql", "sum("}, {"promql", `info(up)`},
	} {
		t.Run(test.language+test.query, func(t *testing.T) {
			query, err := ScopeExpression(test.query, test.language, "cluster", "namespace")
			if err == nil || query != "" {
				t.Fatalf("invalid expression was accepted: %q", query)
			}
		})
	}
}
