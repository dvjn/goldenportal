//go:build e2e

package entity

import (
	"testing"
	"time"

	"github.com/dvjn/goldenportal/internal/pgtest"
)

// Volumes like a large instance's: repositories, each with releases and
// production and other deployments.
const (
	volumeRepositories = 5000
	volumeReleases     = 50000
	volumeDeployments  = 100000
)

const volumeRepositoryYAML = `kind: Blueprint
metadata: {identifier: repository, title: Repository}
spec:
  properties:
    latestReleaseAt:
      rollup:
        query: {blueprint: release, filter: {and: [{property: project, op: eq, value: $entity}, {property: upcoming, op: ne, value: true}]}}
        max: releasedAt
    latestReleaseShipsArtifact:
      rollup:
        query: {blueprint: release, filter: {and: [{property: project, op: eq, value: $entity}, {property: upcoming, op: ne, value: true}]}}
        latest: shipsArtifact
        by: releasedAt
    latestProductionDeployNeededApproval:
      rollup:
        query: {blueprint: deployment, filter: {and: [{property: project, op: eq, value: $entity}, {property: production, op: eq, value: true}]}}
        latest: approvalRequired
        by: finishedAt
    productionDeploys:
      rollup:
        query:
          blueprint: deployment
          filter:
            and:
              - {property: project, op: eq, value: $entity}
              - {property: production, op: eq, value: true}
              - {property: finishedAt, op: within, value: 30d}
`

// TestRollupsAtVolume times one full refresh of four rollups over a large
// instance's repositories, releases and deployments, and checks one
// repository's values against what its rows say.
func TestRollupsAtVolume(t *testing.T) {
	db := pgtest.New(t)
	connection := pgtest.Publish(t, db, "connection", "mine", "kind: Connection")
	repositories := pgtest.Publish(t, db, "blueprint", "repository", volumeRepositoryYAML)
	releases := pgtest.Publish(t, db, "blueprint", "release", rollupReleaseYAML)
	deployments := pgtest.Publish(t, db, "blueprint", "deployment", rollupDeploymentYAML)
	now := time.Now().UTC().Truncate(time.Second)
	for _, statement := range []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO entities (blueprint_id, identifier, title, connection_id)
			SELECT $1, 'r' || n, 'Repository ' || n, $2 FROM generate_series(1, $3) n`, []any{repositories, connection, volumeRepositories}},
		{`INSERT INTO entities (blueprint_id, identifier, title, connection_id, relations, properties)
			SELECT $1, 'rel' || n, 'Release ' || n, $2, jsonb_build_object('project', 'r' || (n % $3 + 1)),
				jsonb_build_object('upcoming', n % 10 = 0, 'shipsArtifact', n % 3 = 0,
					'releasedAt', to_char(($4::timestamptz - n * interval '17 minutes') AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS"Z"'))
			FROM generate_series(1, $5) n`, []any{releases, connection, volumeRepositories, now, volumeReleases}},
		{`INSERT INTO entities (blueprint_id, identifier, title, connection_id, relations, properties)
			SELECT $1, 'd' || n, 'Deployment ' || n, $2, jsonb_build_object('project', 'r' || (n % $3 + 1)),
				jsonb_build_object('production', n % 4 = 0, 'approvalRequired', n % 5 = 0,
					'finishedAt', to_char(($4::timestamptz - n * interval '13 minutes') AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS"Z"'))
			FROM generate_series(1, $5) n`, []any{deployments, connection, volumeRepositories, now, volumeDeployments}},
		{`ANALYZE entities`, nil},
	} {
		if _, err := db.ExecContext(t.Context(), statement.sql, statement.args...); err != nil {
			t.Fatal(err)
		}
	}
	f := &rollupFixture{t: t, db: db, store: NewStore(db), connection: connection}
	s := f.schema("repository")

	started := time.Now()
	read, written, err := f.store.refreshAll(t.Context(), s)
	took := time.Since(started)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("one full refresh of 4 rollups over %d repositories, %d releases and %d deployments took %s",
		volumeRepositories, volumeReleases, volumeDeployments, took.Round(time.Millisecond))
	if read != volumeRepositories || written != volumeRepositories {
		t.Errorf("read %d and wrote %d, want every repository", read, written)
	}
	again := time.Now()
	if _, written, err := f.store.refreshAll(t.Context(), s); err != nil || written != 0 {
		t.Errorf("refreshing again wrote %d (%v), want none", written, err)
	}
	t.Logf("refreshing again, with nothing changed, took %s", time.Since(again).Round(time.Millisecond))

	// r5's rows are those whose n % 5000 is 4: no release upcoming, every deployment to production.
	var want struct {
		releasedAt      string
		ships, approval bool
		deploys         int
	}
	if err := db.QueryRowContext(t.Context(), `
		SELECT
			(SELECT max(properties ->> 'releasedAt') FROM entities WHERE blueprint_id = $1 AND relations ->> 'project' = 'r5' AND properties ->> 'upcoming' = 'false'),
			(SELECT (properties ->> 'shipsArtifact')::boolean FROM entities WHERE blueprint_id = $1 AND relations ->> 'project' = 'r5' AND properties ->> 'upcoming' = 'false'
				ORDER BY properties ->> 'releasedAt' DESC, identifier DESC LIMIT 1),
			(SELECT (properties ->> 'approvalRequired')::boolean FROM entities WHERE blueprint_id = $2 AND relations ->> 'project' = 'r5' AND properties ->> 'production' = 'true'
				ORDER BY properties ->> 'finishedAt' DESC, identifier DESC LIMIT 1),
			(SELECT count(*) FROM entities WHERE blueprint_id = $2 AND relations ->> 'project' = 'r5' AND properties ->> 'production' = 'true'
				AND (properties ->> 'finishedAt')::timestamptz >= now() - interval '30 days')`,
		releases, deployments).Scan(&want.releasedAt, &want.ships, &want.approval, &want.deploys); err != nil {
		t.Fatal(err)
	}
	f.wantDerived("repository", "r5", map[string]any{
		"latestReleaseAt": want.releasedAt, "latestReleaseShipsArtifact": want.ships,
		"latestProductionDeployNeededApproval": want.approval, "productionDeploys": float64(want.deploys),
	})
}
