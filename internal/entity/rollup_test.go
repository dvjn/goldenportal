package entity

import (
	"strings"
	"testing"

	"github.com/dvjn/goldenportal/internal/blueprint"
)

func mustBlueprint(t *testing.T, source string) blueprint.Spec {
	t.Helper()
	spec, issues := blueprint.Parse(source)
	if blueprint.HasErrors(issues) {
		t.Fatalf("%+v", issues)
	}

	return spec
}

// TestBrokenRollupLeavesTheRest checks a rollup that no longer compiles,
// as one of a blueprint not yet published, is left out of the refresh,
// with its arguments, while the others stay in it.
func TestBrokenRollupLeavesTheRest(t *testing.T) {
	tag := mustBlueprint(t, "kind: Blueprint\nmetadata: {identifier: tag, title: Tag}\nspec:\n  properties:\n    project: {relation: repository}\n")
	repository := mustBlueprint(t, `kind: Blueprint
metadata: {identifier: repository, title: Repository}
spec:
  properties:
    pipelines: {rollup: {query: {blueprint: pipeline, filter: {property: name, op: eq, value: x}}}}
    tags: {rollup: {query: {blueprint: tag, filter: {property: project, op: eq, value: $entity}}}}
`)
	plan := compileRollups(Schema{Blueprint: repository, Blueprints: map[string]blueprint.Spec{"tag": tag, "repository": repository}})
	if len(plan.props) != 1 || plan.props[0].ID != "tags" || len(plan.broken) != 1 || !strings.Contains(plan.broken[0].Error(), "pipelines") {
		t.Fatalf("plan has %d rollups, broken %v; want tags in it and pipelines broken", len(plan.props), plan.broken)
	}
	if len(plan.args) != 2 || !strings.Contains(plan.read, "$1") || !strings.Contains(plan.read, "LIMIT $2") {
		t.Errorf("args %v for\n%s\nwant only the batch's", plan.args, plan.read)
	}
}

// TestRollupSQL checks a rollup compiles to a subquery on the entity it's
// for: $entity is a containment on the related entities' own column, which
// its GIN index answers, $entity.<property> reads the entity's row, and
// latest orders by its by, newest first.
func TestRollupSQL(t *testing.T) {
	release := mustBlueprint(t, `kind: Blueprint
metadata: {identifier: release, title: Release}
spec:
  properties:
    project: {relation: repository}
    branch: {type: string}
    releasedAt: {type: string, format: date-time}
    shipsArtifact: {type: boolean}
`)
	repository := mustBlueprint(t, `kind: Blueprint
metadata: {identifier: repository, title: Repository}
spec:
  properties:
    defaultBranch: {type: string}
    latestShips:
      rollup:
        query: {blueprint: release, filter: {and: [{property: project, op: eq, value: $entity}, {property: branch, op: eq, value: $entity.defaultBranch}]}}
        latest: shipsArtifact
        by: releasedAt
`)
	s := Schema{Blueprint: repository, Blueprints: map[string]blueprint.Spec{"release": release, "repository": repository}}
	prop, _ := repository.Property("latestShips")
	c := s.compiler(false)
	got, err := c.rollup(s, prop)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`e.relations @> jsonb_build_object('project', to_jsonb(parent.identifier))`,
		`e.properties @> jsonb_build_object('branch', parent.properties -> 'defaultBranch')`,
		`SELECT e.properties -> 'shipsArtifact' FROM entities e`,
		`ORDER BY gp_time((e.properties -> 'releasedAt' #>> '{}')) DESC NULLS LAST, e.identifier DESC LIMIT 1`,
	} {
		if !strings.Contains(got.sql, want) {
			t.Errorf("rollup SQL\n%s\nlacks %s", got.sql, want)
		}
	}
	if len(c.args) != 0 {
		t.Errorf("args = %v, want $entity read from the row, not passed", c.args)
	}
	if field, err := fieldFor(s, false, "latestShips"); err != nil || field.value != `e.derived -> 'latestShips'` || field.kind != "boolean" {
		t.Errorf("latestShips reads %+v (%v), want the derived column, typed by what it takes", field, err)
	}
}
