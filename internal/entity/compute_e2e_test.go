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

	"github.com/dvjn/goldenportal/internal/blueprint"
)

// Computed properties beside the worked examples' rollups: some read
// rollups, lookups and computes worked out at write, so they're worked
// out at each refresh, and topicCount at each write.
const (
	computedRepositoryProperties = `    topicCount: {type: integer, compute: '.topics | length'}
    ownerChannel: {lookup: owner.slackChannel}
    ownerRepositories: {lookup: owner.repositories}
    releaseState:
      type: string
      compute: 'if .latestReleaseAt == null then "never" elif .latestReleaseShipsArtifact then "ships" else "no-artifact" end'
    reachable: {type: boolean, compute: '.ownerChannel != null'}
    busy: {type: boolean, compute: '.topicCount > 0 and .versionCount > 1'}
    crowded: {type: boolean, compute: '.ownerRepositories > 1'}
`
	computedTeamYAML = rollupTeamYAML + `    slackChannel: {type: string}
`
)

var computedRepositoryYAML = strings.Replace(rollupRepositoryYAML, "  catalog:", computedRepositoryProperties+"  catalog:", 1)

// computedAtRefresh are the repository computes its refresh works out.
var computedAtRefresh = []string{"releaseState", "reachable", "busy", "crowded"}

// refreshedComputes is what's stored of a repository's computedAtRefresh.
func (f *rollupFixture) refreshedComputes(id string) map[string]any {
	f.t.Helper()
	derived := f.derived("repository", id)
	out := map[string]any{}
	for _, name := range computedAtRefresh {
		if value, ok := derived[name]; ok {
			out[name] = value
		}
	}

	return out
}

func (f *rollupFixture) wantRefreshed(id string, want map[string]any) {
	f.t.Helper()
	if got := f.refreshedComputes(id); !maps.Equal(got, want) {
		f.t.Errorf("repository %s computes %v, want %v", id, got, want)
	}
}

// computedColumn is what a repository's write stored of its computes.
func (f *rollupFixture) computedColumn(id string) map[string]any {
	f.t.Helper()
	var raw []byte
	if err := f.db.QueryRowContext(f.t.Context(), `
		SELECT e.computed FROM entities e JOIN config_documents b ON b.id = e.blueprint_id
		WHERE b.identifier = 'repository' AND e.identifier = $1`, id).Scan(&raw); err != nil {
		f.t.Fatal(err)
	}
	values := map[string]any{}
	if err := json.Unmarshal(raw, &values); err != nil {
		f.t.Fatal(err)
	}

	return values
}

func newComputedFixture(t *testing.T) *rollupFixture {
	t.Helper()
	f := newRollupFixture(t)
	f.republish("repository", computedRepositoryYAML)
	f.republish("team", computedTeamYAML)

	return f
}

// TestComputesReadingRollupsAndLookups checks a compute reading rollups,
// lookups and computes worked out at write holds what it gives over the
// data as it is now, after each change to what it reads: its own row's
// write, a rollup it reads, the entity a lookup reads, and a rollup a
// lookup reads. A connection's write never overwrites it.
func TestComputesReadingRollupsAndLookups(t *testing.T) {
	f := newComputedFixture(t)
	followed := refreshInPlace(t)
	now := time.Now().UTC().Truncate(time.Second)
	at := func(days int) string { return now.AddDate(0, 0, -days).Format(time.RFC3339) }
	f.seedExamples(now)

	Changed(t.Context(), f.db, "repository")
	f.wantRefreshed("api", map[string]any{"releaseState": "no-artifact", "reachable": false, "busy": false, "crowded": true})
	f.wantRefreshed("ui", map[string]any{"releaseState": "ships", "reachable": false, "busy": false, "crowded": false})
	f.wantRefreshed("empty", map[string]any{"releaseState": "never", "reachable": false, "busy": false, "crowded": true})
	if got := f.computedColumn("api"); !maps.Equal(got, map[string]any{"topicCount": 0.0}) {
		t.Errorf("api's write stored computes %v, want only topicCount", got)
	}

	// A sync of the team a lookup reads.
	f.put("team", "platform", "Platform", map[string]any{"slackChannel": "#platform"})
	Changed(t.Context(), f.db, "team")
	f.wantRefreshed("api", map[string]any{"releaseState": "no-artifact", "reachable": true, "busy": false, "crowded": true})
	f.wantRefreshed("empty", map[string]any{"releaseState": "never", "reachable": true, "busy": false, "crowded": true})
	f.wantRefreshed("ui", map[string]any{"releaseState": "ships", "reachable": false, "busy": false, "crowded": false})

	// A sync of the releases a rollup it reads rolls up; the refresh that
	// wrote follows up, as with the scorecards grading repositories.
	*followed = nil
	f.put("release", "empty-r1", "1.0", map[string]any{"project": "empty", "releasedAt": at(1), "shipsArtifact": true})
	Changed(t.Context(), f.db, "release")
	f.wantRefreshed("empty", map[string]any{"releaseState": "ships", "reachable": true, "busy": false, "crowded": true})
	if !slices.Contains(*followed, "repository") {
		t.Errorf("followed up %v, want repository's refresh followed up", *followed)
	}

	// The repository's own write: what the connection writes leaves the
	// refreshed computes as they are, and the refresh after it reads the
	// compute the write worked out.
	f.put("repository", "api", "API", map[string]any{"owner": "platform", "maintainers": []any{"platform", "web"}, "topics": []any{"go"}})
	if got := f.computedColumn("api"); !maps.Equal(got, map[string]any{"topicCount": 1.0}) {
		t.Errorf("api's write stored computes %v, want only topicCount", got)
	}
	f.wantRefreshed("api", map[string]any{"releaseState": "no-artifact", "reachable": true, "busy": false, "crowded": true})
	Changed(t.Context(), f.db, "repository")
	f.wantRefreshed("api", map[string]any{"releaseState": "no-artifact", "reachable": true, "busy": true, "crowded": true})

	// A rollup it reads drops below what it compares with.
	tag := f.schema("tag").Blueprint
	if err := f.store.Delete(t.Context(), tag.ID, f.connection, "api-1"); err != nil {
		t.Fatal(err)
	}
	Changed(t.Context(), f.db, "tag")
	f.wantRefreshed("api", map[string]any{"releaseState": "no-artifact", "reachable": true, "busy": false, "crowded": true})

	// A rollup on the team a lookup reads: moving ui to platform refreshes
	// teams, then repositories again.
	f.put("repository", "ui", "UI", map[string]any{"owner": "platform", "maintainers": []any{"web"}})
	Changed(t.Context(), f.db, "repository")
	f.wantRefreshed("ui", map[string]any{"releaseState": "ships", "reachable": true, "busy": false, "crowded": true})

	// Nothing changed: nothing written.
	if read, written := f.refresh("repository"); read != 3 || written != 0 {
		t.Errorf("refreshing unchanged data read %d and wrote %d, want 3 and none", read, written)
	}
}

// TestComputesReadAsStoredProperties checks filters, sorts, columns and
// entity reads see a compute worked out at refresh as any stored
// property.
func TestComputesReadAsStoredProperties(t *testing.T) {
	f := newComputedFixture(t)
	refreshInPlace(t)
	f.seedExamples(time.Now().UTC())
	f.put("team", "platform", "Platform", map[string]any{"slackChannel": "#platform"})
	Changed(t.Context(), f.db, "repository")
	s := f.schema("repository")

	m, err := NewMatch(Query{Blueprint: s.Blueprint, Blueprints: s.Blueprints, Ladders: s.Ladders, Filter: &Filter{Property: "reachable", Op: OpEq, Value: true}})
	if err != nil {
		t.Fatal(err)
	}
	rows, _, err := f.store.Rows(t.Context(), m, Order{Sort: "releaseState"}, 10, []Column{{Path: "releaseState"}})
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, r := range rows {
		ids = append(ids, r.Identifier)
	}
	if !slices.Equal(ids, []string{"empty", "api"}) {
		t.Errorf("reachable, sorted by releaseState: %v, want empty (never) then api (no-artifact)", ids)
	}
	where, args, err := Where(s, Filter{Property: "releaseState", Op: OpEq, Value: "ships"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	var n int
	if err := f.db.QueryRowContext(t.Context(), `SELECT count(*) FROM entities e WHERE `+where, args...).Scan(&n); err != nil || n != 1 {
		t.Errorf("Where on releaseState matched %d (%v), want ui", n, err)
	}
	e, err := f.store.Get(t.Context(), "repository", "api")
	if err != nil {
		t.Fatal(err)
	}
	if e.Properties["reachable"] != true || e.Properties["releaseState"] != "no-artifact" || e.Properties["topicCount"] != 0.0 {
		t.Errorf("api reads %v, want its computes among its properties", e.Properties)
	}
}

// TestComputesFedByGroupedAndPerEntityRollups checks computes reading
// rollups come out the same whether the rollups are worked out in one
// grouped scan or a subquery per entity, over several batches.
func TestComputesFedByGroupedAndPerEntityRollups(t *testing.T) {
	f := newComputedFixture(t)
	now := time.Now().UTC().Truncate(time.Second)
	f.seedExamples(now)
	f.put("team", "platform", "Platform", map[string]any{"slackChannel": "#platform"})
	f.put("repository", "api", "API", map[string]any{"owner": "platform", "topics": []any{"go"}})
	if plan := compileRollups(f.schema("repository")); !slices.ContainsFunc(plan.values, func(v rolledUp) bool { return v.grouped != "" }) {
		t.Fatal("no repository rollup is grouped")
	}

	batch := RefreshBatchSize
	t.Cleanup(func() { groupRollups, RefreshBatchSize = true, batch })
	RefreshBatchSize = 2
	worked := func(group bool) map[string]map[string]any {
		t.Helper()
		groupRollups = group
		if _, err := f.db.ExecContext(t.Context(), `UPDATE entities SET derived = '{}'`); err != nil {
			t.Fatal(err)
		}
		f.refresh("repository")
		f.refresh("team")
		f.refresh("repository")
		return map[string]map[string]any{"api": f.refreshedComputes("api"), "ui": f.refreshedComputes("ui"), "empty": f.refreshedComputes("empty")}
	}
	perEntity, inOneScan := worked(false), worked(true)
	want := map[string]map[string]any{
		"api":   {"releaseState": "no-artifact", "reachable": true, "busy": true, "crowded": true},
		"ui":    {"releaseState": "ships", "reachable": false, "busy": false, "crowded": false},
		"empty": {"releaseState": "never", "reachable": true, "busy": false, "crowded": true},
	}
	for id, values := range want {
		if !maps.Equal(perEntity[id], values) || !maps.Equal(inOneScan[id], values) {
			t.Errorf("%s: per entity %v, grouped %v, want %v", id, perEntity[id], inOneScan[id], values)
		}
	}
}

// TestComputesWhenPublished checks a compute that comes to read a rollup
// moves from what writes store to what refreshes do, and one removed
// goes, without touching when entities were updated.
func TestComputesWhenPublished(t *testing.T) {
	f := newComputedFixture(t)
	refreshInPlace(t)
	f.seedExamples(time.Now().UTC())
	f.put("repository", "api", "API", map[string]any{"owner": "platform", "topics": []any{"go"}})
	Changed(t.Context(), f.db, "repository")
	updated := f.updatedAt("repository", "api")

	previous := f.schema("repository").Blueprint
	source := strings.Replace(computedRepositoryYAML, "compute: '.topics | length'", "compute: '(.topics | length) + .versionCount'", 1)
	source = strings.Replace(source, "    busy: {type: boolean, compute: '.topicCount > 0 and .versionCount > 1'}\n", "", 1)
	next, issues := blueprint.Parse(source)
	if blueprint.HasErrors(issues) {
		t.Fatal(issues)
	}
	f.republish("repository", source)
	if err := blueprint.Kind.Published(t.Context(), f.db, &previous, next); err != nil {
		t.Fatal(err)
	}
	if got := f.computedColumn("api"); len(got) != 0 {
		t.Errorf("api's computes stored at write = %v, want topicCount gone now it reads a rollup", got)
	}
	if _, ok := f.derived("repository", "api")["busy"]; ok {
		t.Error("busy kept after it was removed")
	}
	Changed(t.Context(), f.db, "repository")
	if got := f.derived("repository", "api"); got["topicCount"] != 3.0 || got["reachable"] != false {
		t.Errorf("api = %v, want topicCount 3 worked out at refresh", got)
	}
	if !f.updatedAt("repository", "api").Equal(updated) {
		t.Error("publishing changed when the repository was updated")
	}
}

// TestCheckComputesWhenPublishing checks a compute reading itself through
// a lookup of another blueprint's rollup is refused, naming the loop.
func TestCheckComputesWhenPublishing(t *testing.T) {
	f := newComputedFixture(t)
	if issues, err := CheckRollups(t.Context(), f.db, f.schema("repository").Blueprint); err != nil || len(issues) > 0 {
		t.Errorf("repository: %+v (%v), want none", issues, err)
	}
	team := strings.Replace(computedTeamYAML, "  properties:\n",
		"  properties:\n    reachableRepositories: {rollup: {query: {blueprint: repository, filter: {and: [{property: owner, op: eq, value: $entity}, {property: reachable, op: eq, value: true}]}}}}\n", 1)
	f.republish("team", team)
	source := strings.Replace(computedRepositoryYAML, "compute: '.ownerChannel != null'", "compute: '.ownerChannel != null or .ownerReachable > 0'", 1)
	spec, issues := blueprint.Parse(strings.Replace(source, "  catalog:", "    ownerReachable: {lookup: owner.reachableRepositories}\n  catalog:", 1))
	if blueprint.HasErrors(issues) {
		t.Fatal(issues)
	}
	issues, err := CheckRollups(t.Context(), f.db, spec)
	want := "computed properties and rollups can't read each other in a loop, and this one reads itself: " +
		"repository.reachable reads team.reachableRepositories reads repository.reachable"
	if err != nil || len(issues) != 1 || issues[0].Message != want || issues[0].Path != "spec.properties.reachable.compute" {
		t.Errorf("loop: %+v (%v), want %q", issues, err, want)
	}
}

// TestComputesReadingComputesAtRefresh checks a compute reading one that
// reads a rollup, written before it, is worked out at refresh after it,
// and holds what it gives after a sync of what the rollup sums up.
func TestComputesReadingComputesAtRefresh(t *testing.T) {
	f := newComputedFixture(t)
	refreshInPlace(t)
	f.republish("repository", strings.Replace(computedRepositoryYAML, "  catalog:",
		"    shipping: {type: boolean, compute: '.releaseLabel == \"SHIPS\"'}\n"+
			"    releaseLabel: {type: string, compute: '.releaseState | ascii_upcase'}\n  catalog:", 1))
	now := time.Now().UTC().Truncate(time.Second)
	f.seedExamples(now)
	if got := f.computedColumn("empty"); !maps.Equal(got, map[string]any{"topicCount": 0.0}) {
		t.Errorf("empty's write stored computes %v, want only topicCount", got)
	}

	Changed(t.Context(), f.db, "repository")
	want := func(id, label string, shipping bool) {
		t.Helper()
		got := f.derived("repository", id)
		if got["releaseLabel"] != label || got["shipping"] != shipping {
			t.Errorf("%s: releaseLabel %v, shipping %v, want %s and %t", id, got["releaseLabel"], got["shipping"], label, shipping)
		}
	}
	want("empty", "NEVER", false)
	want("ui", "SHIPS", true)

	f.put("release", "empty-r1", "1.0", map[string]any{"project": "empty", "releasedAt": now.AddDate(0, 0, -1).Format(time.RFC3339), "shipsArtifact": true})
	Changed(t.Context(), f.db, "release")
	want("empty", "SHIPS", true)
}

// TestComputeMovesToRefreshWhenWhatItNamesIsAdded checks a compute whose
// expression stays the same, but which comes to read a rollup added under
// a name it already used, leaves what writes stored once published.
func TestComputeMovesToRefreshWhenWhatItNamesIsAdded(t *testing.T) {
	f := newComputedFixture(t)
	refreshInPlace(t)
	source := strings.Replace(computedRepositoryYAML, "  catalog:", "    tagged: {type: boolean, compute: '.tags > 0'}\n  catalog:", 1)
	f.republish("repository", source)
	f.seedExamples(time.Now().UTC())
	if got := f.computedColumn("api"); got["tagged"] != false {
		t.Fatalf("api's write stored computes %v, want tagged false before tags is a rollup", got)
	}

	previous := f.schema("repository").Blueprint
	source = strings.Replace(source, "  catalog:", "    tags: {rollup: {query: {blueprint: tag, filter: {property: project, op: eq, value: $entity}}}}\n  catalog:", 1)
	next, issues := blueprint.Parse(source)
	if blueprint.HasErrors(issues) {
		t.Fatal(issues)
	}
	f.republish("repository", source)
	if err := blueprint.Kind.Published(t.Context(), f.db, &previous, next); err != nil {
		t.Fatal(err)
	}
	if _, ok := f.computedColumn("api")["tagged"]; ok {
		t.Error("api's write-time tagged kept after it came to read a rollup")
	}
	Changed(t.Context(), f.db, "repository")
	if got := f.derived("repository", "api")["tagged"]; got != true {
		t.Errorf("api tagged = %v, want true from its 3 tags", got)
	}
}

// TestComputesThroughLookupsOfTwoRelations checks a blueprint whose only
// refreshed property is a compute reading a lookup across two relations
// is refreshed, and after a change at either hop.
func TestComputesThroughLookupsOfTwoRelations(t *testing.T) {
	f := newComputedFixture(t)
	refreshInPlace(t)
	f.republish("tag", rollupTagYAML+`    channel: {lookup: project.owner.slackChannel}
    announced: {type: boolean, compute: '.channel != null'}
`)
	if plan := compileRollups(f.schema("tag")); len(plan.props) != 0 || !plan.computes || !slices.Equal(plan.lookups, []string{"channel"}) {
		t.Fatalf("tag's plan: rollups %v, computes %t, lookups %v; want only the compute and its lookup", plan.props, plan.computes, plan.lookups)
	}
	f.seedExamples(time.Now().UTC())
	announced := func(id string) any {
		t.Helper()
		return f.derived("tag", id)["announced"]
	}

	Changed(t.Context(), f.db, "tag")
	if announced("api-1") != false || announced("ui-1") != false {
		t.Errorf("before any channel: api-1 %v, ui-1 %v, want false", announced("api-1"), announced("ui-1"))
	}
	// The far hop: a team gets a channel.
	f.put("team", "web", "Web", map[string]any{"slackChannel": "#web"})
	Changed(t.Context(), f.db, "team")
	if announced("api-1") != false || announced("ui-1") != true {
		t.Errorf("web with a channel: api-1 %v, ui-1 %v, want false and true", announced("api-1"), announced("ui-1"))
	}
	// The near hop: api moves to web.
	f.put("repository", "api", "API", map[string]any{"owner": "web"})
	Changed(t.Context(), f.db, "repository")
	if announced("api-1") != true {
		t.Errorf("api moved to web: api-1 %v, want true", announced("api-1"))
	}
}

// TestComputeLoopsCaughtWhicheverIsPublishedLast checks a compute reading
// itself through a lookup of another blueprint's lookup is refused
// whichever of the two is published last, though the one closing it last
// may have no refreshed property of its own.
func TestComputeLoopsCaughtWhicheverIsPublishedLast(t *testing.T) {
	team := strings.Replace(strings.Replace(computedTeamYAML, "    slackChannel: {type: string}\n", "    slackChannel: {lookup: topRepo.reachable}\n", 1),
		"  properties:\n", "  properties:\n    topRepo: {relation: repository}\n", 1)
	const loop = "repository.reachable reads repository.reachable"
	for _, test := range []struct {
		name, first, firstSource, lastSource, path, message string
	}{
		{"team last", "repository", computedRepositoryYAML, team, "spec", closedLoopMessage + loop},
		{
			"repository last", "team", team, computedRepositoryYAML, "spec.properties.reachable.compute",
			"computed properties and rollups can't read each other in a loop, and this one reads itself: " + loop,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := newComputedFixture(t)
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

// TestComputesSeeOnlyLookupsTheyName checks a compute reading its input
// as a whole sees the lookups it names and no others, so adding or
// removing other computes that name other lookups doesn't change it.
func TestComputesSeeOnlyLookupsTheyName(t *testing.T) {
	const seen = "    ownerTitle: {lookup: owner.title}\n" +
		"    seen: {type: array, items: {type: string}, compute: '[keys[] | select(startswith(\"owner\"))] + [.ownerTitle | values]'}\n"
	alone := strings.Replace(rollupRepositoryYAML, "  catalog:", "    ownerChannel: {lookup: owner.slackChannel}\n"+seen+"  catalog:", 1)
	for _, test := range []struct{ name, source string }{
		{"alone", alone},
		{"beside computes naming other lookups", strings.Replace(computedRepositoryYAML, "  catalog:", seen+"  catalog:", 1)},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := newComputedFixture(t)
			f.republish("repository", test.source)
			f.seedExamples(time.Now().UTC())
			// Every lookup has a value to see.
			f.put("team", "platform", "Platform", map[string]any{"slackChannel": "#platform"})
			f.refresh("team")
			f.refresh("repository")
			want := []any{"owner", "ownerTitle", "Platform"}
			if got := f.derived("repository", "api")["seen"]; !reflect.DeepEqual(got, want) {
				t.Errorf("api seen %v, want %v", got, want)
			}
		})
	}
}
