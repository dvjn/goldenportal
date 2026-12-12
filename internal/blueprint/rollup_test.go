package blueprint

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// repositoryYAML has the rollups of the worked examples.
const repositoryYAML = `
kind: Blueprint
metadata: {identifier: repository, title: Repository}
spec:
  properties:
    topics: {type: array}
    owner: {relation: team}
    versionCount:
      title: Versions
      rollup:
        query:
          blueprint: tag
          filter:
            and:
              - {property: project, op: eq, value: $entity}
              - {property: countsAsVersion, op: eq, value: true}
    latestReleaseAt:
      title: Latest Release
      type: string
      format: date-time
      rollup:
        query:
          blueprint: release
          filter:
            and:
              - {property: project, op: eq, value: $entity}
              - {property: upcoming, op: ne, value: true}
        max: releasedAt
    latestReleaseShipsArtifact:
      type: boolean
      rollup:
        query: {blueprint: release, filter: {and: [{property: project, op: eq, value: $entity}, {property: upcoming, op: ne, value: true}]}}
        latest: shipsArtifact
        by: releasedAt
    latestProductionDeployNeededApproval:
      rollup:
        query:
          blueprint: deployment
          filter:
            and:
              - {property: project, op: eq, value: $entity}
              - {property: production, op: eq, value: true}
        latest: approvalRequired
        by: finishedAt
    sonarCoverage:
      type: number
      rollup:
        query: {blueprint: sonar-project, filter: {property: repo, op: eq, value: $entity}}
        latest: coverage
        by: analysedAt
    recentDeploys:
      rollup:
        query: {blueprint: deployment, filter: {and: [{property: project, op: eq, value: $entity}, {property: finishedAt, op: within, value: 30d}]}}
    approvedShare:
      rollup:
        query: {blueprint: deployment, filter: {property: project, op: eq, value: $entity.identifier}}
        share: {property: approvalRequired, op: eq, value: true}
  catalog:
    columns: [owner, latestReleaseAt]
`

func TestParseRollups(t *testing.T) {
	spec := mustParse(t, repositoryYAML)
	for _, want := range []struct {
		id, valueType, format, op, path, blueprint string
	}{
		{"versionCount", "integer", "", "count", "", "tag"},
		{"latestReleaseAt", "string", "date-time", "max", "releasedAt", "release"},
		{"latestReleaseShipsArtifact", "boolean", "", OpLatest, "shipsArtifact", "release"},
		{"latestProductionDeployNeededApproval", "", "", OpLatest, "approvalRequired", "deployment"},
		{"sonarCoverage", "number", "", OpLatest, "coverage", "sonar-project"},
		{"recentDeploys", "integer", "", "count", "", "deployment"},
		{"approvedShare", "number", "", "share", "", "deployment"},
	} {
		prop, ok := spec.Property(want.id)
		if !ok || prop.Rollup == nil {
			t.Fatalf("%s isn't a rollup: %+v", want.id, prop)
		}
		op, path := prop.Rollup.Op()
		if prop.Type != want.valueType || prop.Format != want.format || op != want.op || path != want.path || prop.Rollup.Query.Blueprint != want.blueprint {
			t.Errorf("%s = %s %s, %s %s of %s; want %+v", want.id, prop.Type, prop.Format, op, path, prop.Rollup.Query.Blueprint, want)
		}
		if !prop.Derived() || !prop.Refreshed() || spec.HasProperty(want.id) {
			t.Errorf("%s: want a refreshed derived property connections can't write", want.id)
		}
	}
	ships, _ := spec.Property("latestReleaseShipsArtifact")
	if ships.Rollup.By != "releasedAt" {
		t.Errorf("by = %q", ships.Rollup.By)
	}
	if _, _, problems := spec.ValidateEntity(Entity{Identifier: "r", Properties: map[string]any{"versionCount": 3.0}}); len(problems) != 1 ||
		!strings.Contains(problems[0], "worked out by the portal") {
		t.Errorf("writing a rollup: %v", problems)
	}
}

func TestParseRollupProblems(t *testing.T) {
	for _, test := range []struct{ name, property, want string }{
		{"no query", `{rollup: {max: releasedAt}}`, "add the query whose entities it rolls up"},
		{"no blueprint", `{rollup: {query: {filter: {property: project, op: eq, value: $entity}}}}`, "add the blueprint whose entities it rolls up"},
		{"two ops", `{rollup: {query: {blueprint: release}, max: releasedAt, sum: size}}`, "a rollup takes one of"},
		{"latest and an op", `{rollup: {query: {blueprint: release}, max: releasedAt, latest: name, by: releasedAt}}`, "a rollup takes one of"},
		{"latest without by", `{rollup: {query: {blueprint: release}, latest: name}}`, "latest needs by"},
		{"by without latest", `{rollup: {query: {blueprint: release}, by: releasedAt}}`, "by says which entity is the latest"},
		{"unit", `{rollup: {query: {blueprint: release}, sum: size, unit: MB}}`, "show one with display.unit"},
		{"jq", `{rollup: {query: {blueprint: release}, jq: length}}`, "a rollup can't run jq"},
		{"me", `{rollup: {query: {blueprint: release, filter: {property: author, op: eq, value: $me}}}}`, "can't compare with $me"},
		{"today", `{rollup: {query: {blueprint: release, filter: {property: releasedAt, op: gte, value: $today}}}}`, "can't compare with $today"},
		{"input", `{rollup: {query: {blueprint: release, filter: {property: team, op: eq, value: $input.team}}}}`, "only Home has it"},
		{"unknown entity field", `{rollup: {query: {blueprint: release, filter: {property: team, op: eq, value: $entity.team}}}}`, `has no property "team"`},
		{"rollup of a rollup", `{rollup: {query: {blueprint: release, filter: {property: n, op: eq, value: $entity.others}}}}`, "$entity.others is a rollup too"},
		{"count typed number", `{type: number, rollup: {query: {blueprint: release}}}`, "count gives an integer"},
		{"share typed integer", `{type: integer, rollup: {query: {blueprint: release}, share: {property: ok, op: eq, value: true}}}`, "share gives a number"},
		{"format without type", `{format: date-time, rollup: {query: {blueprint: release}, max: releasedAt}}`, "write the type with the format"},
		{"required", `{required: true, rollup: {query: {blueprint: release}}}`, "required only applies to stored properties"},
		{"enum", `{enum: [1], rollup: {query: {blueprint: release}}}`, "enum only applies to stored properties"},
		{"compute too", `{type: integer, compute: '1', rollup: {query: {blueprint: release}}}`, "only one of them, and this has compute and rollup"},
		{"relation too", `{relation: team, rollup: {query: {blueprint: release}}}`, "relations can't have rollup"},
		{"bad path", `{rollup: {query: {blueprint: release}, latest: 'a b', by: releasedAt}}`, "latest takes the path"},
	} {
		source := "kind: Blueprint\nmetadata: {identifier: repository, title: Repository}\nspec:\n  properties:\n" +
			"    others: {rollup: {query: {blueprint: release}}}\n    n: " + test.property
		_, issues := Parse(source + "\n")
		if !slices.ContainsFunc(issues, func(i Issue) bool { return i.Severity == SeverityError && strings.Contains(i.Message, test.want) }) {
			t.Errorf("%s: issues %+v, want one saying %q", test.name, issues, test.want)
		}
	}
}

func TestRetentionRulesCantCompareRollups(t *testing.T) {
	_, issues := Parse(`kind: Blueprint
metadata: {identifier: repository, title: Repository}
spec:
  properties:
    createdOn: {type: string, format: date-time}
    versions: {rollup: {query: {blueprint: tag}}}
  retention:
    by: createdOn
    keep: 30d
    rules:
      - filter: {property: versions, op: gt, value: 0}
        keep: 90d
`)
	if !slices.ContainsFunc(issues, func(i Issue) bool { return strings.Contains(i.Message, "changes without its row being written") }) {
		t.Errorf("issues = %+v, want the rule on a rollup refused", issues)
	}
}

func TestDiffRollups(t *testing.T) {
	previous := mustParse(t, repositoryYAML)
	next := mustParse(t, strings.Replace(strings.Replace(repositoryYAML, "max: releasedAt", "min: releasedAt", 1),
		"    sonarCoverage:", "    tags:\n      rollup: {query: {blueprint: tag, filter: {property: project, op: eq, value: $entity}}}\n    sonarCoverage:", 1))
	changes := Diff(previous, next)
	got := map[string]Change{}
	for _, c := range changes {
		got[c.ID] = c
	}
	if c := got["tags"]; c.Change != ChangeAdded || c.Detail != "rolls up count of tag" || c.Breaking {
		t.Errorf("added rollup = %+v", c)
	}
	if c := got["latestReleaseAt"]; c.Change != ChangeChanged || !strings.Contains(c.Detail, "rollup") || c.Breaking {
		t.Errorf("changed rollup = %+v", c)
	}
}

// computesYAML has computed properties beside the worked examples' rollups:
// some read a rollup or a lookup, so they're worked out at each refresh,
// and the rest at each write.
const computesYAML = repositoryYAML + `    ownerChannel: {lookup: owner.slackChannel}
    shipping: {type: boolean, compute: '.releaseLabel == "SHIPS"'}
    releaseLabel: {type: string, compute: '.releaseState | ascii_upcase'}
    releaseState:
      type: string
      compute: 'if .latestReleaseAt == null then "never" elif .latestReleaseShipsArtifact then "ships" else "no-artifact" end'
    reachable:
      type: boolean
      compute: '.ownerChannel != null'
    quoted: {type: boolean, compute: '.["versionCount"] > 0'}
    topicCount: {type: integer, compute: '.topics | length'}
    lookalike: {type: boolean, compute: '.ownerChannelName != null or .title == "versionCount" or .["sonar" + "Coverage"] != null'}
`

func TestComputesReadingRollupsAndLookups(t *testing.T) {
	spec := mustParse(t, strings.Replace(computesYAML, "  catalog:\n    columns: [owner, latestReleaseAt]\n", "", 1))
	for id, want := range map[string][]string{
		"releaseState": {"latestReleaseAt", "latestReleaseShipsArtifact"},
		"releaseLabel": {"releaseState"},
		"shipping":     {"releaseLabel"},
		"reachable":    {"ownerChannel"},
		"quoted":       {"versionCount"},
		"topicCount":   nil,
		"lookalike":    nil,
	} {
		prop, _ := spec.Property(id)
		if got := spec.RefreshedInputs(prop); !slices.Equal(got, want) {
			t.Errorf("%s reads %v, want %v", id, got, want)
		}
		if prop.Refreshed() != (want != nil) || !prop.Derived() {
			t.Errorf("%s refreshed %t, want %t", id, prop.Refreshed(), want != nil)
		}
	}

	entity := Entity{Identifier: "api", Title: "API", Properties: map[string]any{"topics": []any{"go"}}, Relations: map[string]any{"owner": "platform"}}
	values, problems := spec.Compute(t.Context(), entity)
	if !reflect.DeepEqual(values, map[string]any{"topicCount": 1.0, "lookalike": false}) || len(problems) > 0 {
		t.Errorf("at write: %v %v, want only what reads neither a rollup nor a lookup", values, problems)
	}
	values, problems = spec.ComputeRefreshed(t.Context(), entity, map[string]any{
		"topicCount": 1.0, "latestReleaseAt": "2026-12-01T00:00:00Z", "latestReleaseShipsArtifact": true, "versionCount": 0.0,
	}, map[string]any{"ownerChannel": "#platform"}, spec.RefreshOrder())
	if !reflect.DeepEqual(values, map[string]any{
		"releaseState": "ships", "releaseLabel": "SHIPS", "shipping": true, "reachable": true, "quoted": false,
	}) || len(problems) > 0 {
		t.Errorf("at refresh: %v %v", values, problems)
	}
	values, _ = spec.ComputeRefreshed(t.Context(), entity, nil, nil, spec.RefreshOrder())
	if !reflect.DeepEqual(values, map[string]any{
		"releaseState": "never", "releaseLabel": "NEVER", "shipping": false, "reachable": false, "quoted": false,
	}) {
		t.Errorf("at refresh with nothing rolled up or looked up: %v", values)
	}
}

func TestComputesReadingRollupsRefused(t *testing.T) {
	for _, test := range []struct{ name, extra, want string }{
		{"retention", `    createdOn: {type: string, format: date-time}
  retention:
    by: createdOn
    keep: 30d
    rules:
      - filter: {property: reachable, op: eq, value: true}
        keep: 90d
`, "reachable reads a rollup or a lookup, so it's worked out after each sync, and a retention rule can't compare it"},
		{"$entity", `    recent: {rollup: {query: {blueprint: release, filter: {property: reachable, op: eq, value: $entity.reachable}}}}
`, "$entity.reachable reads a rollup or a lookup, so it's worked out after each sync, and a rollup can't compare with it"},
	} {
		_, issues := Parse(`kind: Blueprint
metadata: {identifier: repository, title: Repository}
spec:
  properties:
    owner: {relation: team}
    ownerChannel: {lookup: owner.slackChannel}
    reachable: {type: boolean, compute: '.ownerChannel != null'}
` + test.extra)
		if !slices.ContainsFunc(issues, func(i Issue) bool { return i.Severity == SeverityError && strings.Contains(i.Message, test.want) }) {
			t.Errorf("%s: issues %+v, want one saying %q", test.name, issues, test.want)
		}
	}
}

// TestComputationsSayWhenWorkedOut checks a compute whose expression stays
// the same while a property it names comes to be a lookup counts as
// changed, so publishing recomputes what writes stored and drops its old
// value, though no property was removed.
func TestComputationsSayWhenWorkedOut(t *testing.T) {
	source := `kind: Blueprint
metadata: {identifier: repository, title: Repository}
spec:
  properties:
    owner: {relation: team}
    reachable: {type: boolean, compute: '.channel != null'}
`
	before := mustParse(t, source)
	after := mustParse(t, source+"    channel: {lookup: owner.slackChannel}\n")
	was, _ := before.Property("reachable")
	now, _ := after.Property("reachable")
	if was.Compute != now.Compute || was.Refreshed() || !now.Refreshed() {
		t.Fatalf("reachable at refresh: %t then %t", was.Refreshed(), now.Refreshed())
	}
	if reflect.DeepEqual(before.computations(), after.computations()) {
		t.Errorf("computations %v and %v, want them to differ", before.computations(), after.computations())
	}
}

func TestComputesReadComputes(t *testing.T) {
	spec := mustParse(t, `kind: Blueprint
metadata: {identifier: repository, title: Repository}
spec:
  properties:
    topics: {type: array}
    tagged: {type: boolean, compute: '.topicCount > 0'}
    topicCount: {type: integer, compute: '.topics | length'}
`)
	values, problems := spec.Compute(t.Context(), Entity{Identifier: "api", Properties: map[string]any{"topics": []any{"go"}}})
	if !reflect.DeepEqual(values, map[string]any{"topicCount": 1.0, "tagged": true}) || len(problems) > 0 {
		t.Errorf("at write: %v %v, want tagged worked out after the topicCount it reads", values, problems)
	}

	_, issues := Parse(`kind: Blueprint
metadata: {identifier: repository, title: Repository}
spec:
  properties:
    a: {type: integer, compute: '.c + 1'}
    b: {type: integer, compute: '.a + 1'}
    c: {type: integer, compute: '.b + 1'}
    d: {type: integer, compute: '.d // 0'}
`)
	want := "computed properties can't read each other in a loop, and this one reads itself: a reads c reads b reads a"
	if len(issues) != 1 || issues[0].Message != want || issues[0].Path != "spec.properties.a.compute" {
		t.Errorf("issues %+v, want one saying %q", issues, want)
	}
}

func TestDiffComputeTiming(t *testing.T) {
	source := `kind: Blueprint
metadata: {identifier: repository, title: Repository}
spec:
  properties:
    owner: {relation: team}
    reachable: {type: boolean, compute: '.channel != null'}
`
	written := mustParse(t, source)
	afterSync := mustParse(t, source+"    channel: {lookup: owner.slackChannel}\n")
	find := func(changes []Change) Change {
		for _, c := range changes {
			if c.ID == "reachable" {
				return c
			}
		}
		return Change{}
	}
	if c := find(Diff(written, afterSync)); c.Change != ChangeChanged || c.Detail != "is now worked out after each sync, as it reads a rollup or lookup" {
		t.Errorf("to after each sync: %+v", c)
	}
	if c := find(Diff(afterSync, written)); c.Detail != "is now worked out as entities are written, as it no longer reads a rollup or lookup" {
		t.Errorf("back to as written: %+v", c)
	}
	if c := find(Diff(afterSync, afterSync)); c.ID != "" {
		t.Errorf("unchanged: %+v", c)
	}

	// The expression and the timing change in one publish: one change, as
	// the publish dialog shows a row for each property.
	reworded := mustParse(t, strings.Replace(source, "'.channel != null'", "'.title != null'", 1)+"    channel: {lookup: owner.slackChannel}\n")
	var rows []Change
	for _, c := range Diff(afterSync, reworded) {
		if c.ID == "reachable" {
			rows = append(rows, c)
		}
	}
	want := "changes the compute, and is now worked out as entities are written, as it no longer reads a rollup or lookup"
	if len(rows) != 1 || rows[0].Detail != want {
		t.Errorf("expression and timing changed: %+v, want one change saying %q", rows, want)
	}
	if encoded, _ := json.Marshal(afterSync.Properties[1]); !strings.Contains(string(encoded), `"afterSync":true`) {
		t.Errorf("reachable reads as %s, want afterSync in it", encoded)
	}
}

// TestComputesSeeOnlyComputesTheyName checks a compute reading its input
// as a whole, as keys does, gives the same value whatever order the
// properties are written in, as written and at refresh: it sees the
// computes it names, not those that happen to be worked out before it.
func TestComputesSeeOnlyComputesTheyName(t *testing.T) {
	const head = `kind: Blueprint
metadata: {identifier: repository, title: Repository}
spec:
  properties:
    topics: {type: array}
    versionCount: {rollup: {query: {blueprint: tag}}}
`
	const (
		written      = "    early: {type: integer, compute: '1'}\n"
		writtenKeys  = "    writtenKeys: {type: integer, compute: 'keys | length'}\n"
		refreshed    = "    late: {type: integer, compute: '.versionCount + 1'}\n"
		refreshedKey = "    refreshedKeys: {type: integer, compute: '(keys | length) + (.versionCount * 0)'}\n"
	)
	entity := Entity{Identifier: "api", Properties: map[string]any{"topics": []any{"go"}}}
	known := map[string]any{"versionCount": 2.0}
	var seen []map[string]any
	for _, order := range []string{
		written + writtenKeys + refreshed + refreshedKey,
		writtenKeys + written + refreshedKey + refreshed,
	} {
		spec := mustParse(t, head+order)
		atWrite, _ := spec.Compute(t.Context(), entity)
		atRefresh, _ := spec.ComputeRefreshed(t.Context(), entity, known, nil, spec.RefreshOrder())
		seen = append(seen, map[string]any{"write": atWrite, "refresh": atRefresh})
	}
	if !reflect.DeepEqual(seen[0], seen[1]) {
		t.Errorf("declared one way: %v\nthe other way: %v", seen[0], seen[1])
	}
	// topics, identifier, title and blueprint; at refresh, versionCount too.
	if got := seen[0]["write"].(map[string]any)["writtenKeys"]; got != 4.0 {
		t.Errorf("writtenKeys = %v, want 4: topics and the built-ins, without early", got)
	}
	if got := seen[0]["refresh"].(map[string]any)["refreshedKeys"]; got != 5.0 {
		t.Errorf("refreshedKeys = %v, want 5: with versionCount, without late", got)
	}
}
