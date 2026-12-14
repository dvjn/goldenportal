//go:build e2e

package entity

import (
	"encoding/json"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	gofrSQL "gofr.dev/pkg/gofr/datasource/sql"

	"github.com/dvjn/goldenportal/internal/blueprint"
	"github.com/dvjn/goldenportal/internal/configdoc"
	"github.com/dvjn/goldenportal/internal/pgtest"
)

// The worked examples' blueprints: repositories rolling up their tags,
// releases, deployments and Sonar projects, and teams rolling up their
// repositories.
const (
	rollupTagYAML = `kind: Blueprint
metadata: {identifier: tag, title: Tag}
spec:
  properties:
    project: {relation: repository}
    countsAsVersion:
      type: boolean
      compute: '.title | test("^v?[0-9]+\\.[0-9]+\\.[0-9]+$")'
`
	rollupReleaseYAML = `kind: Blueprint
metadata: {identifier: release, title: Release}
spec:
  properties:
    project: {relation: repository}
    upcoming: {type: boolean}
    releasedAt: {type: string, format: date-time}
    shipsArtifact: {type: boolean}
`
	rollupDeploymentYAML = `kind: Blueprint
metadata: {identifier: deployment, title: Deployment}
spec:
  properties:
    project: {relation: repository}
    production: {type: boolean}
    approvalRequired: {type: boolean}
    finishedAt: {type: string, format: date-time}
`
	rollupSonarYAML = `kind: Blueprint
metadata: {identifier: sonar-project, title: Sonar Project}
spec:
  properties:
    repo: {relation: repository}
    gate: {type: string}
    coverage: {type: number}
    analysedAt: {type: string, format: date-time}
`
	rollupRepositoryYAML = `kind: Blueprint
metadata: {identifier: repository, title: Repository}
spec:
  properties:
    topics: {type: array}
    owner: {relation: team}
    maintainers: {relation: team, many: true}
    readiness: {scorecard: repository-health}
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
    sonarGate:
      type: string
      rollup:
        query: {blueprint: sonar-project, filter: {property: repo, op: eq, value: $entity}}
        latest: gate
        by: analysedAt
    sonarCoverage:
      rollup:
        query: {blueprint: sonar-project, filter: {property: repo, op: eq, value: $entity}}
        latest: coverage
        by: analysedAt
  catalog:
    columns: [owner, latestReleaseAt]
`
	rollupTeamYAML = `kind: Blueprint
metadata: {identifier: team, title: Team}
spec:
  properties:
    repositories:
      rollup:
        query: {blueprint: repository, filter: {property: owner, op: eq, value: $entity}}
    maintained:
      rollup:
        query: {blueprint: repository, filter: {property: maintainers, op: eq, value: $entity}}
    goldShare:
      rollup:
        query: {blueprint: repository, filter: {property: owner, op: eq, value: $entity}}
        share: {property: readiness, op: eq, value: gold}
    productionDeploys:
      rollup:
        query:
          blueprint: deployment
          filter:
            and:
              - {property: project.owner, op: eq, value: $entity}
              - {property: production, op: eq, value: true}
              - {property: finishedAt, op: within, value: 30d}
    firstDeployAt:
      rollup:
        query: {blueprint: deployment, filter: {property: project.owner, op: eq, value: $entity.identifier}}
        min: finishedAt
`
	rollupHealthYAML = `kind: Scorecard
metadata: {identifier: repository-health, title: Repository Health}
spec:
  blueprint: repository
  tiers:
    - name: bronze
      criteria:
        hasVersion: {check: {property: versionCount, op: gt, value: 0}}
    - name: gold
      criteria:
        ships: {check: {property: latestReleaseShipsArtifact, op: eq, value: true}}
`
)

// rollupFixture is a database with the worked examples' blueprints
// published, and a connection writing their entities.
type rollupFixture struct {
	t          *testing.T
	db         *gofrSQL.DB
	store      Store
	connection string
}

func newRollupFixture(t *testing.T) *rollupFixture {
	t.Helper()
	db := pgtest.New(t)
	f := &rollupFixture{t: t, db: db, store: NewStore(db), connection: pgtest.Publish(t, db, "connection", "mine", "kind: Connection")}
	for _, source := range []string{rollupTagYAML, rollupReleaseYAML, rollupDeploymentYAML, rollupSonarYAML, rollupRepositoryYAML, rollupTeamYAML} {
		spec, issues := blueprint.Parse(source)
		if blueprint.HasErrors(issues) {
			t.Fatalf("%s: %+v", spec.Identifier, issues)
		}
		pgtest.Publish(t, db, "blueprint", spec.Identifier, source)
	}
	pgtest.Publish(t, db, "scorecard", "repository-health", rollupHealthYAML)

	return f
}

func (f *rollupFixture) schema(identifier string) Schema {
	f.t.Helper()
	specs, err := blueprint.Published(f.t.Context(), f.db)
	if err != nil {
		f.t.Fatal(err)
	}
	ladders, err := blueprint.Ladders(f.t.Context(), f.db)
	if err != nil {
		f.t.Fatal(err)
	}

	return Schema{Blueprint: specs[identifier], Blueprints: specs, Ladders: ladders}
}

// put writes an entity as the connection does, title and all.
func (f *rollupFixture) put(identifier, id, title string, properties map[string]any) {
	f.t.Helper()
	spec := f.schema(identifier).Blueprint
	clean, _, problems := spec.ValidateEntity(blueprint.Entity{Identifier: id, Title: title, Properties: properties})
	if len(problems) > 0 {
		f.t.Fatalf("%s %s: %v", identifier, id, problems)
	}
	computed, _ := spec.Compute(f.t.Context(), clean)
	w := Write{BlueprintID: spec.ID, Entity: clean, Computed: computed, OccurredAt: spec.RetainedAt(clean)}
	if _, err := f.store.WriteAll(f.t.Context(), f.connection, []Write{w}); err != nil {
		f.t.Fatal(err)
	}
}

func (f *rollupFixture) refresh(identifier string) (read, written int) {
	f.t.Helper()
	read, written, err := f.store.refreshAll(f.t.Context(), f.schema(identifier))
	if err != nil {
		f.t.Fatalf("refresh %s: %v", identifier, err)
	}

	return read, written
}

// republish replaces a published blueprint's source, as publishing does
// before its hooks run.
func (f *rollupFixture) republish(identifier, source string) {
	f.t.Helper()
	if _, err := f.db.ExecContext(f.t.Context(), `
		UPDATE config_versions v SET source = $1 FROM config_documents d
		WHERE d.id = v.document_id AND d.kind = 'blueprint' AND d.identifier = $2`, source, identifier); err != nil {
		f.t.Fatal(err)
	}
}

// derived is what's stored of an entity's rollups.
func (f *rollupFixture) derived(identifier, id string) map[string]any {
	f.t.Helper()
	var raw []byte
	if err := f.db.QueryRowContext(f.t.Context(), `
		SELECT e.derived FROM entities e JOIN config_documents b ON b.id = e.blueprint_id
		WHERE b.identifier = $1 AND e.identifier = $2`, identifier, id).Scan(&raw); err != nil {
		f.t.Fatalf("%s %s: %v", identifier, id, err)
	}
	var values map[string]any
	if err := json.Unmarshal(raw, &values); err != nil {
		f.t.Fatal(err)
	}

	return values
}

func (f *rollupFixture) wantDerived(identifier, id string, want map[string]any) {
	f.t.Helper()
	if got := f.derived(identifier, id); !reflect.DeepEqual(got, want) {
		f.t.Errorf("%s %s derived = %v, want %v", identifier, id, got, want)
	}
}

// grade stores a repository's tier on repository-health, as an evaluation would.
func (f *rollupFixture) grade(repository, tier string) {
	f.t.Helper()
	if _, err := f.db.ExecContext(f.t.Context(), `
		INSERT INTO scorecard_results (scorecard_id, entity_id, tier, tier_rank, score, passed, failed, skipped, pending, criteria)
		SELECT s.id, e.id, $2, 1, 100, 1, 0, 0, 0, '{}'::jsonb
		FROM config_documents s, entities e JOIN config_documents b ON b.id = e.blueprint_id
		WHERE s.kind = 'scorecard' AND s.identifier = 'repository-health' AND b.identifier = 'repository' AND e.identifier = $1
		ON CONFLICT (scorecard_id, entity_id) DO UPDATE SET tier = excluded.tier`, repository, tier); err != nil {
		f.t.Fatal(err)
	}
}

// seedExamples writes repositories with tags, releases, deployments and
// Sonar analyses, and the teams owning them.
func (f *rollupFixture) seedExamples(now time.Time) {
	at := func(days int) string { return now.AddDate(0, 0, -days).Format(time.RFC3339) }
	f.put("team", "platform", "Platform", nil)
	f.put("team", "web", "Web", nil)
	f.put("repository", "api", "API", map[string]any{"owner": "platform", "maintainers": []any{"platform", "web"}})
	f.put("repository", "ui", "UI", map[string]any{"owner": "web", "maintainers": []any{"web"}})
	f.put("repository", "empty", "Empty", map[string]any{"owner": "platform"})

	f.put("tag", "api-1", "v1.0.0", map[string]any{"project": "api"})
	f.put("tag", "api-2", "v1.1.0", map[string]any{"project": "api"})
	f.put("tag", "api-3", "nightly", map[string]any{"project": "api"})
	f.put("tag", "ui-1", "experiment", map[string]any{"project": "ui"})

	f.put("release", "api-r1", "1.0", map[string]any{"project": "api", "releasedAt": at(40), "shipsArtifact": true})
	f.put("release", "api-r2", "1.1", map[string]any{"project": "api", "releasedAt": at(10), "shipsArtifact": false})
	f.put("release", "api-r3", "2.0", map[string]any{"project": "api", "releasedAt": at(-5), "upcoming": true, "shipsArtifact": true})
	// Two at the same time: the highest identifier is the latest.
	f.put("release", "ui-a", "a", map[string]any{"project": "ui", "releasedAt": at(3), "shipsArtifact": false})
	f.put("release", "ui-b", "b", map[string]any{"project": "ui", "releasedAt": at(3), "shipsArtifact": true})

	f.put("deployment", "api-d1", "d1", map[string]any{"project": "api", "production": true, "approvalRequired": true, "finishedAt": at(60)})
	f.put("deployment", "api-d2", "d2", map[string]any{"project": "api", "production": true, "approvalRequired": false, "finishedAt": at(5)})
	f.put("deployment", "api-d3", "d3", map[string]any{"project": "api", "production": false, "approvalRequired": true, "finishedAt": at(1)})
	f.put("deployment", "ui-d1", "d1", map[string]any{"project": "ui", "production": true, "approvalRequired": true, "finishedAt": at(2)})

	f.put("sonar-project", "api-s", "api", map[string]any{"repo": "api", "gate": "OK", "coverage": 82.5, "analysedAt": at(1)})
	f.put("sonar-project", "ui-s", "ui", map[string]any{"repo": "ui", "gate": "ERROR", "coverage": 41.0, "analysedAt": at(1)})
}

// TestRollupsOfTheWorkedExamples checks each worked example's rollup holds
// what its query gives: a count, a date's max, the latest's value with
// ties to the highest identifier, a share over a scorecard's tiers, a
// count through a relation's relation within a window, a many-relation,
// and an empty set storing 0 for a count and nothing for the rest.
func TestRollupsOfTheWorkedExamples(t *testing.T) {
	f := newRollupFixture(t)
	now := time.Now().UTC().Truncate(time.Second)
	at := func(days int) string { return now.AddDate(0, 0, -days).Format(time.RFC3339) }
	f.seedExamples(now)
	f.grade("api", "gold")
	f.grade("empty", "bronze")

	if read, written := f.refresh("repository"); read != 3 || written != 3 {
		t.Errorf("refresh read %d and wrote %d, want 3 and 3", read, written)
	}
	f.wantDerived("repository", "api", map[string]any{
		"versionCount": 2.0, "latestReleaseAt": at(10), "latestReleaseShipsArtifact": false,
		"latestProductionDeployNeededApproval": false, "sonarGate": "OK", "sonarCoverage": 82.5,
	})
	f.wantDerived("repository", "ui", map[string]any{
		"versionCount": 0.0, "latestReleaseAt": at(3), "latestReleaseShipsArtifact": true,
		"latestProductionDeployNeededApproval": true, "sonarGate": "ERROR", "sonarCoverage": 41.0,
	})
	f.wantDerived("repository", "empty", map[string]any{"versionCount": 0.0})

	f.refresh("team")
	f.wantDerived("team", "platform", map[string]any{
		"repositories": 2.0, "maintained": 1.0, "goldShare": 50.0, "productionDeploys": 1.0, "firstDeployAt": at(60),
	})
	f.wantDerived("team", "web", map[string]any{"repositories": 1.0, "maintained": 2.0, "goldShare": 0.0, "productionDeploys": 1.0, "firstDeployAt": at(2)})

	if read, written := f.refresh("repository"); read != 3 || written != 0 {
		t.Errorf("refreshing again read %d and wrote %d, want 3 and none", read, written)
	}
}

// TestRollupsReadAsStoredProperties checks filters, sorts, columns and
// scorecard-style conditions read a rollup as any stored property, typed
// by its op or the value it takes.
func TestRollupsReadAsStoredProperties(t *testing.T) {
	f := newRollupFixture(t)
	now := time.Now().UTC().Truncate(time.Second)
	f.seedExamples(now)
	f.refresh("repository")
	s := f.schema("repository")

	match := func(filter Filter) []string {
		t.Helper()
		m, err := NewMatch(Query{Blueprint: s.Blueprint, Blueprints: s.Blueprints, Ladders: s.Ladders, Filter: &filter})
		if err != nil {
			t.Fatal(err)
		}
		rows, _, err := f.store.Rows(t.Context(), m, Order{Sort: "-latestReleaseAt"}, 10, []Column{{Path: "sonarCoverage"}, {Path: "latestReleaseAt"}})
		if err != nil {
			t.Fatal(err)
		}
		var ids []string
		for _, r := range rows {
			ids = append(ids, r.Identifier)
		}
		return ids
	}
	for _, test := range []struct {
		name   string
		filter Filter
		want   []string
	}{
		{"count", Filter{Property: "versionCount", Op: OpGt, Value: 0.0}, []string{"api"}},
		{"date within", Filter{Property: "latestReleaseAt", Op: OpWithin, Value: "7d"}, []string{"ui"}},
		{"latest", Filter{Property: "latestReleaseShipsArtifact", Op: OpEq, Value: true}, []string{"ui"}},
		{"inferred number", Filter{Property: "sonarCoverage", Op: OpGte, Value: 80.0}, []string{"api"}},
		{"inferred boolean", Filter{Property: "latestProductionDeployNeededApproval", Op: OpEq, Value: true}, []string{"ui"}},
		{"exists, sorted newest first", Filter{Property: "latestReleaseAt", Op: OpExists}, []string{"ui", "api"}},
		{"beside a stored relation", Filter{Property: "owner", Op: OpEq, Value: "platform"}, []string{"api", "empty"}},
	} {
		if got := match(test.filter); !slices.Equal(got, test.want) {
			t.Errorf("%s: %v, want %v", test.name, got, test.want)
		}
	}

	where, args, err := Where(s, Filter{Property: "sonarGate", Op: OpEq, Value: "OK"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	var n int
	if err := f.db.QueryRowContext(t.Context(), `SELECT count(*) FROM entities e WHERE `+where, args...).Scan(&n); err != nil || n != 1 {
		t.Errorf("Where on a rollup matched %d (%v), want 1", n, err)
	}
	if info, err := Describe(s, "sonarCoverage"); err != nil || info.Property == nil || info.Property.Type != "number" {
		t.Errorf("sonarCoverage is %+v (%v), want typed number by the value it takes", info.Property, err)
	}
	e, err := f.store.Get(t.Context(), "repository", "api")
	if err != nil {
		t.Fatal(err)
	}
	if got := slices.Sorted(maps.Keys(e.Properties)); !slices.Contains(got, "sonarGate") || e.Properties["versionCount"] != 2.0 {
		t.Errorf("api reads %v, want its rollups among its properties", e.Properties)
	}
}

// TestBrokenRollupsReadEmpty checks a rollup of a blueprint not yet
// published, and one reading a property its blueprint has since dropped,
// store nothing, while the blueprint's other rollups refresh.
func TestBrokenRollupsReadEmpty(t *testing.T) {
	f := newRollupFixture(t)
	f.seedExamples(time.Now().UTC())
	f.republish("repository", strings.Replace(rollupRepositoryYAML, "    versionCount:",
		"    pipelines: {rollup: {query: {blueprint: pipeline}}}\n    versionCount:", 1))
	if read, written := f.refresh("repository"); read != 3 || written != 3 {
		t.Errorf("refresh read %d and wrote %d, want every repository beside the broken rollup", read, written)
	}
	if got := f.derived("repository", "api"); got["versionCount"] != 2.0 || got["sonarGate"] != "OK" || got["pipelines"] != nil {
		t.Errorf("api = %v, want its rollups but pipelines", got)
	}

	f.republish("release", strings.Replace(rollupReleaseYAML, "    releasedAt: {type: string, format: date-time}\n", "", 1))
	f.refresh("repository")
	got := f.derived("repository", "api")
	if got["latestReleaseAt"] != nil || got["latestReleaseShipsArtifact"] != nil || got["versionCount"] != 2.0 || got["sonarCoverage"] != 82.5 {
		t.Errorf("api = %v, want the rollups by releasedAt gone and the rest kept", got)
	}
}

func TestCheckRollup(t *testing.T) {
	f := newRollupFixture(t)
	repositories := f.schema("repository")
	for _, prop := range repositories.Blueprint.Properties {
		if prop.Rollup != nil {
			if err := CheckRollup(repositories, prop); err != nil {
				t.Errorf("%s: %v", prop.ID, err)
			}
		}
	}
	for _, test := range []struct{ name, property, want string }{
		{"unknown field", `{rollup: {query: {blueprint: release, filter: {property: nope, op: eq, value: $entity}}}}`, `release has no property "nope"`},
		{"sum of text", `{rollup: {query: {blueprint: sonar-project}, sum: gate}}`, "sum works on numbers"},
		{"by a boolean", `{rollup: {query: {blueprint: release}, latest: releasedAt, by: shipsArtifact}}`, "by says which entity is the latest by a date or number"},
		{"wrong type", `{type: number, rollup: {query: {blueprint: release}, max: releasedAt}}`, "max of releasedAt gives date-time, so leave type out or write type: string with format: date-time"},
		{"wrong format", `{type: string, format: date, rollup: {query: {blueprint: release}, max: releasedAt}}`, "gives date-time"},
		{"in $entity", `{rollup: {query: {blueprint: release, filter: {property: project, op: in, values: [$entity]}}}}`, "can't compare with $entity"},
		{"contains $entity", `{rollup: {query: {blueprint: release, filter: {property: project, op: contains, value: $entity}}}}`, "can't compare with $entity"},
		{"many $entity field", `{rollup: {query: {blueprint: release, filter: {property: project, op: eq, value: $entity.topics}}}}`, "holds a list or an object"},
		{"not published", `{rollup: {query: {blueprint: nothing}}}`, "isn't published"},
	} {
		source := "kind: Blueprint\nmetadata: {identifier: repository, title: Repository}\nspec:\n  properties:\n    topics: {type: array}\n    n: " + test.property + "\n"
		spec, issues := blueprint.Parse(source)
		if blueprint.HasErrors(issues) {
			t.Fatalf("%s: %+v", test.name, issues)
		}
		prop, _ := spec.Property("n")
		s := repositories
		s.Blueprint = spec
		if err := CheckRollup(s, prop); err == nil || !strings.Contains(err.Error(), test.want) {
			t.Errorf("%s: %v, want an error saying %q", test.name, err, test.want)
		}
	}
}

// TestCheckRollupsWhenPublishing checks a blueprint another rolls up can't
// be deleted, blueprints rolling each other up one way publish, a rollup of a blueprint not yet published warns, and a
// rollup reading itself through another blueprint's is refused, naming
// the loop.
func TestCheckRollupsWhenPublishing(t *testing.T) {
	f := newRollupFixture(t)
	if err := blueprint.Kind.Deletable(t.Context(), f.db, "tag"); err == nil || !strings.Contains(err.Error(), "remove the rollups of its entities from repository first") {
		t.Errorf("deleting tag, which repository rolls up: %v", err)
	}
	for _, identifier := range []string{"repository", "team"} {
		issues, err := CheckRollups(t.Context(), f.db, f.schema(identifier).Blueprint)
		if err != nil || len(issues) > 0 {
			t.Errorf("%s: %+v (%v), want none", identifier, issues, err)
		}
	}
	draft := func(property string) blueprint.Spec {
		spec, issues := blueprint.Parse(strings.Replace(rollupRepositoryYAML, "    versionCount:", property+"\n    versionCount:", 1))
		if blueprint.HasErrors(issues) {
			t.Fatalf("%+v", issues)
		}
		return spec
	}
	issues, err := CheckRollups(t.Context(), f.db, draft("    pipelines: {rollup: {query: {blueprint: pipeline}}}"))
	if err != nil || len(issues) != 1 || issues[0].Severity != configdoc.SeverityWarning || !strings.Contains(issues[0].Message, `no blueprint "pipeline" is published yet`) {
		t.Errorf("unpublished: %+v (%v)", issues, err)
	}

	team := strings.Replace(rollupTeamYAML, "  properties:\n", "  properties:\n    mostVersions: {rollup: {query: {blueprint: repository, filter: {property: owner, op: eq, value: $entity}}, max: teamBusy}}\n", 1)
	if _, err := f.db.ExecContext(t.Context(), `UPDATE config_versions v SET source = $1 FROM config_documents d WHERE d.id = v.document_id AND d.identifier = 'team'`, team); err != nil {
		t.Fatal(err)
	}
	issues, err = CheckRollups(t.Context(), f.db, draft("    teamBusy: {rollup: {query: {blueprint: team, filter: {property: mostVersions, op: gt, value: 0}}}}"))
	want := "rollups can't read each other in a loop, and this one reads itself: repository.teamBusy reads team.mostVersions reads repository.teamBusy"
	if err != nil || len(issues) != 1 || issues[0].Message != want || issues[0].Path != "spec.properties.teamBusy.rollup" {
		t.Errorf("loop: %+v (%v), want %q", issues, err, want)
	}
}

// TestRollupLoopsCaughtWhicheverIsPublishedLast checks a loop through a
// lookup a rollup filters on is refused whichever of its two blueprints
// is published last, though the one closing it last may have no rollup
// of its own.
func TestRollupLoopsCaughtWhicheverIsPublishedLast(t *testing.T) {
	team := `kind: Blueprint
metadata: {identifier: team, title: Team}
spec:
  properties:
    topRepo: {relation: repository}
    label: {lookup: topRepo.teamsLabelled}
`
	repository := strings.Replace(rollupRepositoryYAML, "  catalog:",
		"    teamsLabelled: {rollup: {query: {blueprint: team, filter: {property: label, op: eq, value: 1}}}}\n  catalog:", 1)
	const loop = "repository.teamsLabelled reads repository.teamsLabelled"
	for _, test := range []struct {
		name, first, firstSource, lastSource, path, message string
	}{
		{
			"team last", "repository", repository, team, "spec",
			"rollups can't read each other in a loop, and publishing this closes one: " + loop,
		},
		{
			"repository last", "team", team, repository, "spec.properties.teamsLabelled.rollup",
			"rollups can't read each other in a loop, and this one reads itself: " + loop,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := newRollupFixture(t)
			f.republish(test.first, test.firstSource)
			spec, issues := blueprint.Parse(test.lastSource)
			if blueprint.HasErrors(issues) {
				t.Fatal(issues)
			}
			issues, err := CheckRollups(t.Context(), f.db, spec)
			if err != nil || len(issues) != 1 || issues[0].Path != test.path || issues[0].Message != test.message {
				t.Errorf("%+v (%v), want %q at %s", issues, err, test.message, test.path)
			}
		})
	}
}
