package blueprint

import (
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

// TestComputesNamingRollupsWarn checks a computed property naming a
// rollup, as a whole token, is a warning on it naming the rollup, and
// longer names or variables that only start with it aren't.
func TestComputesNamingRollupsWarn(t *testing.T) {
	spec, issues := Parse(`kind: Blueprint
metadata: {identifier: repository, title: Repository}
spec:
  properties:
    latestReleaseAtUTC: {type: string}
    latestReleaseAt: {type: string, format: date-time, rollup: {query: {blueprint: release}, max: releasedAt}}
    releaseState: {type: string, compute: 'if .latestReleaseAt == null then "never" else "released" end'}
    shifted: {type: string, compute: .latestReleaseAtUTC}
    bound: {type: string, compute: '. as $latestReleaseAt | .title'}
`)
	if len(spec.Properties) != 5 || HasErrors(issues) {
		t.Fatalf("issues = %+v, want warnings only", issues)
	}
	want := Issue{
		Severity: SeverityWarning, Path: "spec.properties.releaseState.compute", Line: 7,
		Message: "reads rollup latestReleaseAt, which computed properties can't see yet: it reads empty",
	}
	if len(issues) != 1 || issues[0] != want {
		t.Errorf("issues = %+v, want only %+v", issues, want)
	}
}
