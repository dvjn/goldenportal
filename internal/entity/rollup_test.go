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

// TestRollupLoops checks a rollup reading itself through other rollups, or
// through a scorecard whose checks read it, is a loop, and rollups reading
// each other one way aren't.
func TestRollupLoops(t *testing.T) {
	team := mustBlueprint(t, `kind: Blueprint
metadata: {identifier: team, title: Team}
spec:
  properties:
    busiest: {rollup: {query: {blueprint: repository, filter: {property: owner, op: eq, value: $entity}}, max: releases}}
    gold: {rollup: {query: {blueprint: repository, filter: {property: owner, op: eq, value: $entity}}, share: {property: readiness, op: eq, value: gold}}}
`)
	repository := mustBlueprint(t, `kind: Blueprint
metadata: {identifier: repository, title: Repository}
spec:
  properties:
    owner: {relation: team}
    readiness: {scorecard: health}
    releases: {rollup: {query: {blueprint: release, filter: {property: project, op: eq, value: $entity}}}}
    teamGold: {rollup: {query: {blueprint: team, filter: {property: gold, op: gt, value: 50}}}}
`)
	release := mustBlueprint(t, `kind: Blueprint
metadata: {identifier: release, title: Release}
spec:
  properties:
    project: {relation: repository}
`)
	specs := map[string]blueprint.Spec{"team": team, "repository": repository, "release": release}
	health := blueprint.Ladder{Blueprint: "repository", Tiers: []blueprint.Rung{{Name: "gold"}}}
	ladders := map[string]blueprint.Ladder{"health": health}

	for _, start := range []readNode{{blueprint: "team", property: "busiest"}, {blueprint: "repository", property: "releases"}} {
		if loop := rollupLoop(specs, ladders, start); loop != "" {
			t.Errorf("%s: loop %s, want none", start, loop)
		}
	}
	health.Conditions = []Filter{{Property: "teamGold", Op: OpGt, Value: 0.0}}
	ladders["health"] = health
	want := "team.gold reads scorecard health reads repository.teamGold reads team.gold"
	if loop := rollupLoop(specs, ladders, readNode{blueprint: "team", property: "gold"}); loop != want {
		t.Errorf("loop = %q, want %q", loop, want)
	}
	if loop := ScorecardLoop(specs, ladders, "health"); !strings.HasPrefix(loop, "scorecard health reads") {
		t.Errorf("scorecard loop = %q", loop)
	}
	self := mustBlueprint(t, `kind: Blueprint
metadata: {identifier: release, title: Release}
spec:
  properties:
    project: {relation: repository}
    big: {rollup: {query: {blueprint: release, filter: {property: big, op: gt, value: 1}}}}
`)
	specs["release"] = self
	if loop := rollupLoop(specs, ladders, readNode{blueprint: "release", property: "big"}); loop != "release.big reads release.big" {
		t.Errorf("self loop = %q", loop)
	}
}

// TestGroupedRollups checks which rollups are worked out for a batch in one
// grouped scan: those whose filter compares a relation of the entities
// they read with $entity, alone or among what it ANDs, and nothing else
// with it. Hops, ORs, NOTs and other comparisons with $entity stay a
// subquery per entity.
func TestGroupedRollups(t *testing.T) {
	release := mustBlueprint(t, `kind: Blueprint
metadata: {identifier: release, title: Release}
spec:
  properties:
    project: {relation: repository}
    projects: {relation: repository, many: true}
    branch: {type: string}
    releasedAt: {type: string, format: date-time}
`)
	for _, test := range []struct {
		name, rollup string
		want         []string
	}{
		{"relation", `{query: {blueprint: release, filter: {property: project, op: eq, value: $entity}}}`, []string{
			`(CASE WHEN jsonb_typeof(e.relations -> 'project') = 'string' THEN e.relations -> 'project' #>> '{}' END) IN (SELECT identifier FROM batch)`,
			`GROUP BY (CASE WHEN`,
		}},
		{"identifier", `{query: {blueprint: release, filter: {and: [{property: project, op: eq, value: $entity.identifier}, {property: branch, op: eq, value: main}]}}, max: releasedAt}`, []string{
			`e.properties @> $1::jsonb`, `max(gp_time(`,
		}},
		{"many-relation", `{query: {blueprint: release, filter: {property: projects, op: eq, value: $entity}}, latest: branch, by: releasedAt}`, []string{
			`CROSS JOIN LATERAL (SELECT DISTINCT item #>> '{}' AS key FROM jsonb_array_elements(CASE WHEN jsonb_typeof(e.relations -> 'projects') = 'array'`,
			`SELECT DISTINCT ON (k.key) k.key AS key, e.properties -> 'branch' AS v`,
			`ORDER BY k.key, gp_time((e.properties -> 'releasedAt' #>> '{}')) DESC NULLS LAST, e.identifier DESC`,
		}},
		{"hop", `{query: {blueprint: release, filter: {property: project.defaultBranch, op: eq, value: $entity.defaultBranch}}}`, nil},
		{"another $entity", `{query: {blueprint: release, filter: {and: [{property: project, op: eq, value: $entity}, {property: branch, op: eq, value: $entity.defaultBranch}]}}}`, nil},
		{"or", `{query: {blueprint: release, filter: {or: [{property: project, op: eq, value: $entity}, {property: branch, op: eq, value: main}]}}}`, nil},
		{"not", `{query: {blueprint: release, filter: {not: {property: project, op: eq, value: $entity}}}}`, nil},
		{"ne", `{query: {blueprint: release, filter: {property: project, op: ne, value: $entity}}}`, nil},
		{"not a relation", `{query: {blueprint: release, filter: {property: branch, op: eq, value: $entity}}}`, nil},
		{"no filter", `{query: {blueprint: release}}`, nil},
	} {
		repository := mustBlueprint(t, "kind: Blueprint\nmetadata: {identifier: repository, title: Repository}\nspec:\n  properties:\n    defaultBranch: {type: string}\n    n: {rollup: "+test.rollup+"}\n")
		s := Schema{Blueprint: repository, Blueprints: map[string]blueprint.Spec{"release": release, "repository": repository}}
		prop, _ := repository.Property("n")
		got, err := s.compiler(false).rollup(s, prop)
		if err != nil {
			t.Fatalf("%s: %v", test.name, err)
		}
		if (got.grouped != "") != (test.want != nil) || (got.grouped == "") == (got.sql == "") {
			t.Errorf("%s: grouped %q, per entity %q", test.name, got.grouped, got.sql)
		}
		for _, want := range test.want {
			if !strings.Contains(got.grouped, want) {
				t.Errorf("%s: grouped SQL\n%s\nlacks %s", test.name, got.grouped, want)
			}
		}
	}
}
