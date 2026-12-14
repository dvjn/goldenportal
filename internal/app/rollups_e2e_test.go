//go:build e2e

package app

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"gofr.dev/pkg/gofr"
	"gofr.dev/pkg/gofr/container"
	gofrSQL "gofr.dev/pkg/gofr/datasource/sql"
	"gofr.dev/pkg/gofr/logging"

	"github.com/dvjn/goldenportal/internal/auth"
	"github.com/dvjn/goldenportal/internal/blueprint"
	"github.com/dvjn/goldenportal/internal/configdoc"
	"github.com/dvjn/goldenportal/internal/entity"
	"github.com/dvjn/goldenportal/internal/httpx/httpxtest"
	"github.com/dvjn/goldenportal/internal/pgtest"
	"github.com/dvjn/goldenportal/internal/scorecard"
)

const (
	tagYAML = `kind: Blueprint
metadata: {identifier: tag, title: Tag}
spec:
  properties:
    project: {relation: repository}
`
	repositoryYAML = `kind: Blueprint
metadata: {identifier: repository, title: Repository}
spec:
  properties:
    language: {type: string}
`
	countedRepositoryYAML = repositoryYAML + `    versionCount:
      rollup:
        query: {blueprint: tag, filter: {property: project, op: eq, value: $entity}}
    versioned: {type: boolean, compute: '.versionCount > 0'}
`
	versionedYAML = `kind: Scorecard
metadata: {identifier: versioned, title: Versioned}
spec:
  blueprint: repository
  tiers:
    - name: bronze
      criteria:
        hasVersion: {check: {property: versionCount, op: gt, value: 0}}
        versioned: {check: {property: versioned, op: eq, value: true}}
`
)

// TestRollupsWiredAsTheServerWiresThem checks, through the hooks the
// server registers, that publishing a rollup fills it in, and a refresh
// that changes it, and a compute reading it, evaluates the scorecards
// grading its blueprint, whose checks read both.
func TestRollupsWiredAsTheServerWiresThem(t *testing.T) {
	db := pgtest.New(t)
	routes := httpxtest.New()
	blueprint.Register(routes, []blueprint.Checker{entity.CheckRollups}, blueprintPublished(func(*gofr.Context) {}))
	entity.Register(routes, entity.DefaultRetentionSchedule, entity.DefaultRefreshSchedule, rollupsRefreshed)
	scorecard.Register(routes, scorecard.DefaultEvaluationSchedule, nil)
	ctx := builder(t, db)
	writer := pgtest.Publish(t, db, "connection", "seed", "kind: Connection")

	publish(t, ctx, "blueprints", "tag", tagYAML)
	publish(t, ctx, "blueprints", "repository", repositoryYAML)
	if _, err := db.ExecContext(t.Context(), `
		INSERT INTO entities (blueprint_id, identifier, title, connection_id, relations)
		SELECT b.id, v.identifier, v.identifier, $1, v.relations::jsonb
		FROM config_documents b JOIN (VALUES ('repository', 'api', '{}'), ('repository', 'web', '{}'),
			('tag', 'v1', '{"project": "api"}')) v (blueprint, identifier, relations) ON b.identifier = v.blueprint
		WHERE b.kind = 'blueprint'`, writer); err != nil {
		t.Fatal(err)
	}

	publish(t, ctx, "blueprints", "repository", countedRepositoryYAML)
	waitFor(t, "api's versionCount filled in by the publish", func() bool {
		values := derived(t, db, "api")
		return values["versionCount"] == 1.0 && values["versioned"] == true
	})

	publish(t, ctx, "scorecards", "versioned", versionedYAML)
	waitFor(t, "web evaluated without a version", func() bool { tier, ok := tierOf(t, db, "web"); return ok && tier == "" })
	if _, err := db.ExecContext(t.Context(), `
		INSERT INTO entities (blueprint_id, identifier, title, connection_id, relations)
		SELECT id, 'v2', 'v2', $1, '{"project": "web"}' FROM config_documents WHERE kind = 'blueprint' AND identifier = 'tag'`, writer); err != nil {
		t.Fatal(err)
	}
	entity.Changed(t.Context(), db, "tag")
	waitFor(t, "web bronze once its refreshed versionCount re-evaluated it", func() bool {
		tier, _ := tierOf(t, db, "web")
		return tier == "bronze"
	})
}

func builder(t *testing.T, db *gofrSQL.DB) *gofr.Context {
	t.Helper()
	ctx := auth.WithPrincipal(t.Context(), auth.Principal{Role: auth.RoleBuilder})
	logger := logging.NewLogger(logging.FATAL)

	return &gofr.Context{
		Context: ctx, Container: &container.Container{Logger: logger, SQL: db},
		ContextLogger: logging.ContextLoggerFor(ctx, logger),
	}
}

func publish(t *testing.T, ctx *gofr.Context, plural, identifier, source string) {
	t.Helper()
	d, ok := configdoc.DocumentsOf(plural)
	if !ok {
		t.Fatalf("no %s registered", plural)
	}
	if _, err := d.SaveDraft(ctx, identifier, source); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Publish(ctx, identifier, true); err != nil {
		t.Fatalf("%s %s: %v", plural, identifier, err)
	}
}

func derived(t *testing.T, db *gofrSQL.DB, repository string) map[string]any {
	t.Helper()
	var raw []byte
	if err := db.QueryRowContext(t.Context(), `
		SELECT e.derived FROM entities e JOIN config_documents b ON b.id = e.blueprint_id
		WHERE b.identifier = 'repository' AND e.identifier = $1`, repository).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	values := map[string]any{}
	if err := json.Unmarshal(raw, &values); err != nil {
		t.Fatal(err)
	}

	return values
}

func tierOf(t *testing.T, db *gofrSQL.DB, repository string) (string, bool) {
	t.Helper()
	var tier string
	err := db.QueryRowContext(context.Background(), `
		SELECT r.tier FROM scorecard_results r JOIN entities e ON e.id = r.entity_id WHERE e.identifier = $1`, repository).Scan(&tier)

	return tier, err == nil
}

// waitFor waits for what work running after a change does, and fails
// once it's waited long enough.
func waitFor(t *testing.T, what string, done func() bool) {
	t.Helper()
	for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		if done() {
			return
		}
	}
	t.Fatalf("waited in vain for %s", what)
}
