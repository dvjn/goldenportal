//go:build e2e

package connection

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gorilla/mux"
	"gofr.dev/pkg/gofr"
	"gofr.dev/pkg/gofr/container"
	gofrHTTP "gofr.dev/pkg/gofr/http"
	"gofr.dev/pkg/gofr/logging"

	"github.com/dvjn/goldenportal/internal/auth"
	"github.com/dvjn/goldenportal/internal/pgtest"
)

// TestProtectionReadWhenMapped checks a published connection asks GitLab
// for environments' protection in a sync, a webhook event and its check
// only when a published blueprint's environments source names
// _protection.
func TestProtectionReadWhenMapped(t *testing.T) {
	for name, properties := range map[string]string{
		"mapped":   "{protection: ._protection}",
		"unmapped": "{name: .name}",
	} {
		t.Run(name, func(t *testing.T) {
			db := pgtest.New(t)
			f := newGitLabFixture(t)
			blueprintID := pgtest.Publish(t, db, "blueprint", "environment", `kind: Blueprint
metadata: {identifier: environment, title: Environment}
spec:
  properties:
    protection: {type: array, items: {type: object}}
    name: {type: string}
  sources:
    - connection: gitlab
      resource: environments
      entity:
        identifier: ._project + "/" + .name
        properties: `+properties+`
`)
			pgtest.Publish(t, db, Name, "gitlab", connectionYAML(f.url()))
			ctx, cancel := builderContext(db)
			defer cancel()
			asked := func() int {
				n := 0
				for _, r := range f.asked() {
					if strings.Contains(r, "/protected_environments") {
						n++
					}
				}
				return n
			}

			if _, err := Sync(t.Context(), db, "gitlab", TriggerManual, ModeComplete); err != nil {
				t.Fatal(err)
			}
			synced := asked()
			// The sync's entity has the protection that applies, the
			// project's own and its group's, only when mapped.
			var rules int
			if err := db.QueryRowContext(t.Context(), `SELECT coalesce(jsonb_array_length(properties->'protection'), 0) FROM entities
				WHERE blueprint_id = $1 AND identifier = 'acme/api/production'`, blueprintID).Scan(&rules); err != nil {
				t.Fatal(err)
			}
			if want := map[string]int{"mapped": 2, "unmapped": 0}[name]; rules != want {
				t.Errorf("acme/api/production has %d protection rules, want %d", rules, want)
			}

			if _, err := CheckNow(ctx, "gitlab"); err != nil {
				t.Fatal(err)
			}
			checked := asked() - synced

			before := webhookKey
			t.Cleanup(func() { webhookKey = before })
			webhookKey = "key"
			req := httptest.NewRequest(http.MethodPost, auth.IngestPrefix+"gitlab", strings.NewReader(
				`{"object_kind": "deployment", "deployment_id": 21, "environment": "staging", "project": {"id": 1, "path_with_namespace": "acme/api", "default_branch": "main"}}`))
			req.Header.Set("X-Gitlab-Token", WebhookSecret("gitlab"))
			req.Header.Set("X-Gitlab-Event", "Deployment Hook")
			auth.Middleware(nil, false)(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
				r = mux.SetURLVars(r, map[string]string{"connection": "gitlab"})
				if run, err := ingest(&gofr.Context{
					Context: r.Context(), Request: gofrHTTP.NewRequest(r),
					Container: &container.Container{Logger: logging.NewLogger(logging.FATAL), SQL: db},
				}); err != nil || run.(*Run).Received != 1 {
					t.Errorf("event: run %+v, %v, want the environment received", run, err)
				}
			})).ServeHTTP(httptest.NewRecorder(), req)
			received := asked() - synced - checked

			if mapped := name == "mapped"; (synced > 0) != mapped || (checked > 0) != mapped || (received > 0) != mapped {
				t.Errorf("asked for protected environments %d times syncing, %d checking and %d receiving, want them asked for each only when mapped",
					synced, checked, received)
			}
		})
	}
}
