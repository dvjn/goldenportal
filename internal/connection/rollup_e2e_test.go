//go:build e2e

package connection

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"gofr.dev/pkg/gofr"
	"gofr.dev/pkg/gofr/container"
	gofrSQL "gofr.dev/pkg/gofr/datasource/sql"
	"gofr.dev/pkg/gofr/logging"

	"github.com/dvjn/goldenportal/internal/auth"
	"github.com/dvjn/goldenportal/internal/blueprint"
	"github.com/dvjn/goldenportal/internal/configdoc"
	"github.com/dvjn/goldenportal/internal/httpx/httpxtest"
	"github.com/dvjn/goldenportal/internal/pgtest"
)

// Repositories counting their pipelines, read by the GitLab fixture, and
// an estate counting every repository.
const (
	rolledRepositoryYAML = `kind: Blueprint
metadata: {identifier: repository, title: Repository}
spec:
  properties:
    pipelines: {rollup: {query: {blueprint: pipeline, filter: {property: project, op: eq, value: $entity}}}}
` + repositorySources
	rolledPipelineYAML = `kind: Blueprint
metadata: {identifier: pipeline, title: Pipeline}
spec:
  properties:
    project: {relation: repository}
  sources:
    - connection: gitlab
      resource: pipelines
      mode: upsert
      entity:
        identifier: ._project + "#" + (.id | tostring)
        properties: {project: ._project}
`
	estateYAML = `kind: Blueprint
metadata: {identifier: estate, title: Estate}
spec:
  properties:
    repositories: {rollup: {query: {blueprint: repository}}}
    tickets: {rollup: {query: {blueprint: ticket}}}
`
	ticketYAML = "kind: Blueprint\nmetadata: {identifier: ticket, title: Ticket}\nspec:\n  properties:\n    note: {type: string}\n"
)

// derivedValue waits for a refresh after a change, which runs after the
// change returns, to store want, and fails once it's waited long enough.
func derivedValue(t *testing.T, db *gofrSQL.DB, bp, identifier, key string, want float64) {
	t.Helper()
	var got any
	for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		var raw []byte
		err := db.QueryRowContext(t.Context(), `
			SELECT e.derived FROM entities e JOIN config_documents b ON b.id = e.blueprint_id
			WHERE b.identifier = $1 AND e.identifier = $2`, bp, identifier).Scan(&raw)
		if err != nil {
			t.Fatal(err)
		}
		var values map[string]any
		if err := json.Unmarshal(raw, &values); err != nil {
			t.Fatal(err)
		}
		if got = values[key]; got == want {
			return
		}
	}
	t.Fatalf("%s %s %s = %v, want %v once refreshed", bp, identifier, key, got, want)
}

// TestSyncsRefreshRollups checks a sync refreshes the rollups reading what
// it wrote, and what its reconcile deleted.
func TestSyncsRefreshRollups(t *testing.T) {
	db := pgtest.New(t)
	f := &syncFixture{t: t, db: db, gitlab: newGitLabFixture(t)}
	f.repositoryID = pgtest.Publish(t, db, "blueprint", "repository", rolledRepositoryYAML)
	f.pipelineID = pgtest.Publish(t, db, "blueprint", "pipeline", rolledPipelineYAML)
	estate := pgtest.Publish(t, db, "blueprint", "estate", estateYAML)
	pgtest.Publish(t, db, "blueprint", "ticket", ticketYAML)
	f.id = pgtest.Publish(t, db, Name, "gitlab", connectionYAML(f.gitlab.url()))
	f.stray(f.repositoryID, "acme/gone")
	f.stray(estate, "all")

	if run := f.sync(); !slices.Equal(run.changedBlueprints(), []string{"pipeline", "repository"}) {
		t.Errorf("the first sync changed %v, want pipeline and repository", run.changedBlueprints())
	}
	derivedValue(t, db, "estate", "all", "repositories", 4)
	derivedValue(t, db, "repository", "acme/api", "pipelines", float64(f.pipelinesOf("acme/api")))
	// The second reads the same pipelines and deletes the repository it
	// missed twice, so only repositories' readers refresh.
	if run := f.sync(); !slices.Equal(run.changedBlueprints(), []string{"repository"}) {
		t.Errorf("the second sync changed %v, want repository alone", run.changedBlueprints())
	}
	derivedValue(t, db, "estate", "all", "repositories", 3)
}

func (f *syncFixture) pipelinesOf(project string) int {
	f.t.Helper()
	var n int
	if err := f.db.QueryRowContext(f.t.Context(), `SELECT count(*) FROM entities WHERE blueprint_id = $1 AND relations ->> 'project' = $2`,
		f.pipelineID, project).Scan(&n); err != nil || n == 0 {
		f.t.Fatalf("%s has %d pipelines (%v), want some", project, n, err)
	}

	return n
}

// TestActionWritesRefreshRollups checks an action's write and removal of
// an entity refresh the rollups reading it, as does deleting the
// connection, which takes its entities with it.
func TestActionWritesRefreshRollups(t *testing.T) {
	db := pgtest.New(t)
	for _, source := range []string{estateYAML, ticketYAML, "kind: Blueprint\nmetadata: {identifier: repository, title: Repository}\nspec:\n  properties: {}\n"} {
		spec, _ := blueprint.Parse(source)
		pgtest.Publish(t, db, "blueprint", spec.Identifier, source)
	}
	pgtest.Publish(t, db, Name, "actions", "kind: Connection")
	seed := pgtest.Publish(t, db, Name, "seed", "kind: Connection")
	if _, err := db.ExecContext(t.Context(), `
		INSERT INTO entities (blueprint_id, identifier, title, connection_id)
		SELECT id, 'all', 'All', $1 FROM config_documents WHERE identifier = 'estate'`, seed); err != nil {
		t.Fatal(err)
	}

	for _, id := range []string{"t1", "t2"} {
		if _, err := WriteEntity(t.Context(), db, "", "actions", "ticket", blueprint.Entity{Identifier: id, Properties: map[string]any{"note": "x"}}, false); err != nil {
			t.Fatal(err)
		}
	}
	derivedValue(t, db, "estate", "all", "tickets", 2)
	if err := RemoveEntity(t.Context(), db, "", "actions", "ticket", "t1"); err != nil {
		t.Fatal(err)
	}
	derivedValue(t, db, "estate", "all", "tickets", 1)

	configdoc.Register(httpxtest.New(), Kind)
	connections, _ := configdoc.DocumentsOf("connections")
	ctx, cancel := builderContext(db)
	defer cancel()
	ctx.ContextLogger = logging.ContextLoggerFor(ctx, ctx.Logger)
	if err := connections.Delete(ctx, "actions", "actions"); err != nil {
		t.Fatal(err)
	}
	derivedValue(t, db, "estate", "all", "tickets", 0)
}

// pathRequest is a request's path parameters, as the router gives them.
type pathRequest struct {
	ctx    context.Context
	params map[string]string
}

func (r pathRequest) Context() context.Context     { return r.ctx }
func (r pathRequest) Param(string) string          { return "" }
func (r pathRequest) PathParam(name string) string { return r.params[name] }
func (r pathRequest) Bind(any) error               { return nil }
func (r pathRequest) HostName() string             { return "" }
func (r pathRequest) Params(string) []string       { return nil }

// ingestContext is a request to an ingest path, with a token, as the
// server hands it to its handler.
func ingestContext(t *testing.T, db *gofrSQL.DB, method, path, token, body string, params map[string]string) *gofr.Context {
	t.Helper()
	var got context.Context
	handler := auth.Middleware(nil, false)(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { got = r.Context() }))
	r := httptest.NewRequestWithContext(t.Context(), method, path, strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer "+token)
	r.Header.Set("Content-Type", "application/json")
	handler.ServeHTTP(httptest.NewRecorder(), r)
	if got == nil {
		t.Fatal("the ingest request didn't reach its handler")
	}
	logger := logging.NewLogger(logging.FATAL)

	return &gofr.Context{
		Context: got, Request: pathRequest{ctx: got, params: params},
		Container: &container.Container{Logger: logger, SQL: db}, ContextLogger: logging.ContextLoggerFor(got, logger),
	}
}

// TestPushesRefreshRollups checks a push, and a delete through the ingest
// API, refresh the rollups reading the blueprints they changed, and a
// push that fails after writing refreshes what it wrote.
func TestPushesRefreshRollups(t *testing.T) {
	db := pgtest.New(t)
	for _, source := range []string{
		estateYAML, "kind: Blueprint\nmetadata: {identifier: repository, title: Repository}\nspec:\n  properties: {}\n",
		ticketYAML + "  sources:\n    - connection: tracker\n      resource: tickets\n      entity: {identifier: .id, properties: {note: .note}}\n",
		"kind: Blueprint\nmetadata: {identifier: comment, title: Comment}\nspec:\n  properties: {}\n" +
			"  sources:\n    - connection: tracker\n      resource: comments\n      entity: {identifier: .id}\n",
	} {
		spec, _ := blueprint.Parse(source)
		pgtest.Publish(t, db, "blueprint", spec.Identifier, source)
	}
	tracker := pgtest.Publish(t, db, Name, "tracker", `kind: Connection
metadata: {identifier: tracker, title: Tracker}
spec:
  connector:
    type: http
    config:
      resources:
        tickets:
          push: {items: '.body.tickets[]?'}
        comments:
          push: {items: '.body.comments[]?'}
`)
	if _, err := db.ExecContext(t.Context(), `INSERT INTO ingestion_tokens (connection_id, name, prefix, secret_hash) VALUES ($1, 'push', 'gp', $2)`,
		tracker, auth.HashSecret("secret")); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(t.Context(), `
		INSERT INTO entities (blueprint_id, identifier, title, connection_id)
		SELECT id, 'all', 'All', $1 FROM config_documents WHERE identifier = 'estate'`, tracker); err != nil {
		t.Fatal(err)
	}

	ctx := ingestContext(t, db, http.MethodPost, auth.IngestPrefix+"tracker", "secret",
		`{"tickets": [{"id": "t1", "note": "a"}, {"id": "t2", "note": "b"}]}`, map[string]string{"connection": "tracker"})
	run, err := receive(ctx)
	if err != nil || run.Created != 2 {
		t.Fatalf("push: %+v, %v", run, err)
	}
	if !slices.Equal(run.changedBlueprints(), []string{"ticket"}) {
		t.Errorf("the push changed %v, want ticket alone of the connection's blueprints", run.changedBlueprints())
	}
	derivedValue(t, db, "estate", "all", "tickets", 2)

	ctx = ingestContext(t, db, http.MethodDelete, auth.IngestPrefix+"tracker/entities/ticket/t1", "secret", "",
		map[string]string{"connection": "tracker", "blueprint": "ticket", "identifier": "t1"})
	if _, err := deleteEntity(ctx); err != nil {
		t.Fatal(err)
	}
	derivedValue(t, db, "estate", "all", "tickets", 1)

	// The push writes its ticket, then fails to record the run.
	if _, err := db.ExecContext(t.Context(), `
		CREATE FUNCTION refuse_runs() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'runs refused'; END $$;
		CREATE TRIGGER refuse_runs BEFORE INSERT ON ingestion_runs FOR EACH ROW EXECUTE FUNCTION refuse_runs()`); err != nil {
		t.Fatal(err)
	}
	ctx = ingestContext(t, db, http.MethodPost, auth.IngestPrefix+"tracker", "secret",
		`{"tickets": [{"id": "t3", "note": "c"}]}`, map[string]string{"connection": "tracker"})
	if _, err := receive(ctx); err == nil || !strings.Contains(err.Error(), "runs refused") {
		t.Fatalf("push = %v, want it to fail recording its run", err)
	}
	derivedValue(t, db, "estate", "all", "tickets", 2)
}
