//go:build e2e

package entity

import (
	"maps"
	"slices"
	"strings"
	"testing"
	"time"
)

// Rollups beside the worked examples', for every op over related entities,
// dates with and without a time, ties, missing values and a condition
// through another relation.
const (
	groupedReleaseYAML = rollupReleaseYAML + `    day: {type: string, format: date}
    size: {type: number}
    team: {relation: team}
    teams: {relation: team, many: true}
`
	groupedRepositoryRollups = `    releases:
      rollup: {query: {blueprint: release, filter: {property: project, op: eq, value: $entity.identifier}}}
    shippedShare:
      rollup:
        query: {blueprint: release, filter: {property: project, op: eq, value: $entity}}
        share: {property: shipsArtifact, op: eq, value: true}
    gates: {rollup: {query: {blueprint: sonar-project, filter: {property: repo, op: eq, value: $entity}}, distinct: gate}}
    sizeSum: {rollup: {query: {blueprint: release, filter: {property: project, op: eq, value: $entity}}, sum: size}}
    sizeAvg: {rollup: {query: {blueprint: release, filter: {property: project, op: eq, value: $entity}}, avg: size}}
    sizeMin: {rollup: {query: {blueprint: release, filter: {property: project, op: eq, value: $entity}}, min: size}}
    sizeP90: {rollup: {query: {blueprint: release, filter: {property: project, op: eq, value: $entity}}, p90: size}}
    firstReleaseAt: {rollup: {query: {blueprint: release, filter: {property: project, op: eq, value: $entity}}, min: releasedAt}}
    firstDay: {rollup: {query: {blueprint: release, filter: {property: project, op: eq, value: $entity}}, min: day}}
    lastDay: {rollup: {query: {blueprint: release, filter: {property: project, op: eq, value: $entity}}, max: day}}
    latestSize: {rollup: {query: {blueprint: release, filter: {property: project, op: eq, value: $entity}}, latest: size, by: day}}
    latestDay: {rollup: {query: {blueprint: release, filter: {property: project, op: eq, value: $entity}}, latest: day, by: size}}
    recentProduction:
      rollup:
        query:
          blueprint: deployment
          filter:
            and:
              - {property: project, op: eq, value: $entity}
              - {property: production, op: eq, value: true}
              - {property: finishedAt, op: within, value: 30d}
    platformReleases:
      rollup:
        query: {blueprint: release, filter: {and: [{property: project, op: eq, value: $entity}, {property: project.owner, op: eq, value: platform}]}}
    settledReleases:
      rollup:
        query: {blueprint: release, filter: {and: [{property: project, op: eq, value: $entity}, {not: {property: upcoming, op: eq, value: true}}]}}
    teamNamedAsThis: {rollup: {query: {blueprint: release, filter: {property: team, op: eq, value: $entity}}}}
    webReleases:
      rollup:
        query: {blueprint: release, filter: {and: [{property: project, op: eq, value: $entity}, {property: teams.title, op: eq, value: Web}]}}
`
	groupedTeamRollups = `    maintainedVersions: {rollup: {query: {blueprint: repository, filter: {property: maintainers, op: eq, value: $entity}}, sum: versionCount}}
    maintainedLatestRelease: {rollup: {query: {blueprint: repository, filter: {property: maintainers, op: eq, value: $entity}}, max: latestReleaseAt}}
    maintainedLatest: {rollup: {query: {blueprint: repository, filter: {property: maintainers, op: eq, value: $entity}}, latest: title, by: latestReleaseAt}}
    latestTeamRelease: {rollup: {query: {blueprint: release, filter: {property: teams, op: eq, value: $entity}}, latest: size, by: day}}
`
)

// TestGroupedRollupsMatchPerEntity checks rollups of the entities related
// to the one they're for come out the same worked out in one grouped scan
// per batch as one subquery per entity, for the worked examples and every
// op, over ties, missing values, empty sets, many-relations holding an
// entity twice, relations holding what isn't an identifier, a relation to
// another blueprint and a condition through a many-relation. The other
// shapes stay one subquery per entity.
func TestGroupedRollupsMatchPerEntity(t *testing.T) {
	f := newRollupFixture(t)
	f.republish("release", groupedReleaseYAML)
	f.republish("repository", strings.Replace(rollupRepositoryYAML, "  catalog:", groupedRepositoryRollups+"  catalog:", 1))
	f.republish("team", rollupTeamYAML+groupedTeamRollups)
	now := time.Now().UTC().Truncate(time.Second)
	f.seedExamples(now)
	f.put("team", "idle", "Idle", nil)
	// Named as the numbers below, which only a text reading of them matches.
	f.put("team", "1", "Team 1", nil)
	f.put("repository", "1", "Repository 1", map[string]any{"owner": "1"})
	f.put("repository", "twice", "Twice", map[string]any{"owner": "web", "maintainers": []any{"web", "platform"}})
	f.put("repository", "one", "One", map[string]any{"owner": "web", "maintainers": []any{"web"}})
	for id, release := range map[string]map[string]any{
		"api-x1": {"project": "api", "day": "2026-01-02", "size": 3.0, "teams": []any{"web", "platform"}},
		"api-x2": {"project": "api", "day": "2026-01-02", "size": 5.0, "teams": []any{"platform", "web"}},
		// A relation to teams, named as a repository is.
		"api-x3": {"project": "api", "day": "2025-12-30", "team": "api"},
		"api-x4": {"project": "api", "size": 9.0},
		"ui-x1":  {"project": "ui", "size": 4.0},
		"ui-x2":  {"project": "ui", "size": 4.0, "day": "2026-02-01", "teams": []any{"web"}},
		"tw-x1":  {"project": "twice", "day": "2026-03-01", "size": 1.5},
		"odd-1":  {"project": "one"},
		"odd-2":  {"project": "one"},
	} {
		f.put("release", id, id, release)
	}
	for _, statement := range []string{
		// What a connection can't write, but a rollup still reads as it
		// finds it: an entity named twice, and values that aren't one.
		`UPDATE entities SET relations = jsonb_set(relations, '{maintainers}', '["web", "web", 1, ["platform"], null]') WHERE identifier = 'twice'`,
		`UPDATE entities SET relations = jsonb_set(relations, '{maintainers}', '"platform"') WHERE identifier = 'one'`,
		`UPDATE entities SET relations = '{"project": ["one"]}' WHERE identifier = 'odd-1'`,
		`UPDATE entities SET relations = '{"project": 1}' WHERE identifier = 'odd-2'`,
	} {
		if _, err := f.db.ExecContext(t.Context(), statement); err != nil {
			t.Fatal(err)
		}
	}
	f.grade("api", "gold")
	f.grade("ui", "bronze")

	grouped := func(identifier string) []string {
		var names []string
		plan := compileRollups(f.schema(identifier))
		for i, value := range plan.values {
			if value.grouped != "" {
				names = append(names, plan.props[i].ID)
			}
		}
		if len(plan.broken) > 0 {
			t.Fatalf("%s: %v", identifier, plan.broken)
		}
		return names
	}
	repositories := f.schema("repository")
	var every []string
	for _, prop := range repositories.Blueprint.Properties {
		if prop.Rollup != nil {
			every = append(every, prop.ID)
		}
	}
	if got := grouped("repository"); !slices.Equal(got, every) {
		t.Errorf("repository groups %v, want every rollup %v", got, every)
	}
	wantTeam := []string{"repositories", "maintained", "maintainedVersions", "maintainedLatestRelease", "maintainedLatest", "latestTeamRelease"}
	if got := grouped("team"); !slices.Equal(got, wantTeam) {
		t.Errorf("team groups %v, want %v: hops, $entity.<property> and shares of tiers stay per entity", got, wantTeam)
	}

	batch := RefreshBatchSize
	t.Cleanup(func() { groupRollups, RefreshBatchSize = true, batch })
	RefreshBatchSize = 2
	worked := func(group bool) map[string]string {
		t.Helper()
		groupRollups = group
		if _, err := f.db.ExecContext(t.Context(), `UPDATE entities SET derived = '{}'`); err != nil {
			t.Fatal(err)
		}
		for _, identifier := range []string{"repository", "team"} {
			if _, written := f.refresh(identifier); written == 0 {
				t.Fatalf("refreshing %s wrote nothing", identifier)
			}
		}
		rows, err := f.db.QueryContext(t.Context(), `
			SELECT b.identifier || ' ' || e.identifier, e.derived::text FROM entities e JOIN config_documents b ON b.id = e.blueprint_id`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		derived := map[string]string{}
		for rows.Next() {
			var id, values string
			if err := rows.Scan(&id, &values); err != nil {
				t.Fatal(err)
			}
			derived[id] = values
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return derived
	}
	perEntity, inOneScan := worked(false), worked(true)
	for _, id := range slices.Sorted(maps.Keys(perEntity)) {
		if inOneScan[id] != perEntity[id] {
			t.Errorf("%s:\n grouped    %s\n per entity %s", id, inOneScan[id], perEntity[id])
		}
	}
	if len(inOneScan) != len(perEntity) {
		t.Errorf("grouped stored %d entities, per entity %d", len(inOneScan), len(perEntity))
	}
	// The cases the comparison stands on hold what they should.
	f.wantDerivedSome("repository", "api", map[string]any{
		"releases": 7.0, "firstDay": "2025-12-30", "lastDay": "2026-01-02", "latestSize": 5.0, "latestDay": nil, "sizeSum": 17.0,
	})
	f.wantDerivedSome("repository", "one", map[string]any{"releases": 0.0, "sizeSum": nil, "latestSize": nil, "gates": 0.0})
	f.wantDerivedSome("repository", "1", map[string]any{"releases": 0.0})
	f.wantDerivedSome("team", "1", map[string]any{"repositories": 1.0, "maintained": 0.0})
	f.wantDerivedSome("repository", "api", map[string]any{"teamNamedAsThis": 1.0, "webReleases": 2.0})
	f.wantDerivedSome("team", "platform", map[string]any{"maintained": 1.0, "latestTeamRelease": 5.0})
	f.wantDerivedSome("team", "web", map[string]any{"maintained": 3.0, "maintainedLatest": "UI", "latestTeamRelease": 4.0})
	f.wantDerivedSome("team", "idle", map[string]any{"repositories": 0.0, "maintained": 0.0, "maintainedLatest": nil})
}

// wantDerivedSome checks some of an entity's stored rollups, nil for none
// stored.
func (f *rollupFixture) wantDerivedSome(identifier, id string, want map[string]any) {
	f.t.Helper()
	got := f.derived(identifier, id)
	for name, value := range want {
		if got[name] != value {
			f.t.Errorf("%s %s %s = %v, want %v", identifier, id, name, got[name], value)
		}
	}
}
