//go:build e2e

package entity

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	gofrSQL "gofr.dev/pkg/gofr/datasource/sql"

	"github.com/dvjn/goldenportal/internal/blueprint"
	"github.com/dvjn/goldenportal/internal/pglock"
)

// refreshInPlace runs the refreshes changes ask for before the change
// returns, and records the blueprints whose refreshes wrote.
func refreshInPlace(t *testing.T) *[]string {
	t.Helper()
	var mu sync.Mutex
	followed := &[]string{}
	previous, previousAfter := background, afterRefresh
	background = func(work func()) { work() }
	afterRefresh = func(_ context.Context, _ Database, identifier string) {
		mu.Lock()
		defer mu.Unlock()
		*followed = append(*followed, identifier)
	}
	t.Cleanup(func() { background, afterRefresh = previous, previousAfter })

	return followed
}

func (f *rollupFixture) updatedAt(identifier, id string) time.Time {
	f.t.Helper()
	var at time.Time
	if err := f.db.QueryRowContext(f.t.Context(), `
		SELECT e.updated_at FROM entities e JOIN config_documents b ON b.id = e.blueprint_id
		WHERE b.identifier = $1 AND e.identifier = $2`, identifier, id).Scan(&at); err != nil {
		f.t.Fatal(err)
	}

	return at
}

// TestRefreshAfterEachChange checks a write, a delete and retention each
// refresh the rollups reading what they changed, which follow up with what
// reads them, and a refresh of the same data writes nothing and leaves
// when entities were updated.
func TestRefreshAfterEachChange(t *testing.T) {
	f := newRollupFixture(t)
	followed := refreshInPlace(t)
	now := time.Now().UTC().Truncate(time.Second)
	at := func(days int) string { return now.AddDate(0, 0, -days).Format(time.RFC3339) }
	f.seedExamples(now)

	Changed(t.Context(), f.db, "repository")
	f.wantDerived("repository", "api", map[string]any{
		"versionCount": 2.0, "latestReleaseAt": at(10), "latestReleaseShipsArtifact": false,
		"latestProductionDeployNeededApproval": false, "sonarGate": "OK", "sonarCoverage": 82.5,
	})
	if got := f.derived("team", "platform")["repositories"]; got != 2.0 {
		t.Errorf("team platform repositories = %v, want 2 once repositories changed", got)
	}
	if !slices.Equal(slices.Sorted(slices.Values(*followed)), []string{"repository", "team"}) {
		t.Errorf("followed up %v, want repository and team", *followed)
	}

	updated := f.updatedAt("repository", "api")
	f.put("tag", "api-4", "v2.0.0", map[string]any{"project": "api"})
	Changed(t.Context(), f.db, "tag")
	if got := f.derived("repository", "api")["versionCount"]; got != 3.0 {
		t.Errorf("versionCount after a tag = %v, want 3", got)
	}
	if !f.updatedAt("repository", "api").Equal(updated) {
		t.Error("a refresh changed when the repository was updated")
	}

	tag := f.schema("tag").Blueprint
	if err := f.store.Delete(t.Context(), tag.ID, f.connection, "api-1"); err != nil {
		t.Fatal(err)
	}
	Changed(t.Context(), f.db, "tag")
	if got := f.derived("repository", "api")["versionCount"]; got != 2.0 {
		t.Errorf("versionCount after a delete = %v, want 2", got)
	}

	// Releases kept a week: api's are older, so it has none left.
	f.republish("release", rollupReleaseYAML+"  retention: {by: releasedAt, keep: 7d}\n")
	if _, err := f.db.ExecContext(t.Context(), `UPDATE entities SET occurred_at = (properties ->> 'releasedAt')::timestamptz WHERE properties ? 'releasedAt'`); err != nil {
		t.Fatal(err)
	}
	if deleted, err := ExpireAll(t.Context(), f.db); err != nil || deleted != 2 {
		t.Fatalf("retention deleted %d (%v), want api's two old releases", deleted, err)
	}
	if got := f.derived("repository", "api"); got["latestReleaseAt"] != nil || got["latestReleaseShipsArtifact"] != nil {
		t.Errorf("api after retention = %v, want no latest release", got)
	}

	*followed = nil
	s := f.schema("repository")
	if read, written, err := f.store.refreshAll(t.Context(), s); err != nil || read != 3 || written != 0 {
		t.Errorf("refreshing unchanged data read %d and wrote %d (%v), want 3 and none", read, written, err)
	}
	Changed(t.Context(), f.db, "deployment")
	if len(*followed) != 0 {
		t.Errorf("a refresh writing nothing followed up %v", *followed)
	}
}

// TestRefreshWhenPublished checks publishing a rollup fills it for every
// entity, and publishing without it strips it without touching when they
// were updated.
func TestRefreshWhenPublished(t *testing.T) {
	f := newRollupFixture(t)
	refreshInPlace(t)
	f.seedExamples(time.Now().UTC())
	tagged := strings.Replace(rollupRepositoryYAML, "    versionCount:",
		"    tags: {rollup: {query: {blueprint: tag, filter: {property: project, op: eq, value: $entity}}}}\n    versionCount:", 1)
	previous := f.schema("repository").Blueprint
	f.republish("repository", tagged)
	Changed(t.Context(), f.db, "repository")
	if got := f.derived("repository", "api")["tags"]; got != 3.0 {
		t.Errorf("tags once published = %v, want 3", got)
	}

	updated := f.updatedAt("repository", "api")
	next := previous
	next.Properties = slices.DeleteFunc(slices.Clone(previous.Properties), func(p blueprint.Property) bool { return p.ID == "versionCount" })
	withTags := f.schema("repository").Blueprint
	if err := blueprint.Kind.Published(t.Context(), f.db, &withTags, next); err != nil {
		t.Fatal(err)
	}
	got := f.derived("repository", "api")
	if _, ok := got["tags"]; ok {
		t.Errorf("derived = %v, want tags gone with its rollup", got)
	}
	if _, ok := got["versionCount"]; ok {
		t.Errorf("derived = %v, want versionCount gone with its rollup", got)
	}
	if got["sonarGate"] != "OK" {
		t.Errorf("derived = %v, want the rollups kept as they were", got)
	}
	if !f.updatedAt("repository", "api").Equal(updated) {
		t.Error("stripping a rollup changed when the repository was updated")
	}
}

// TestRefreshAfterScorecardEvaluation checks a change to a scorecard's
// results refreshes the rollups of its tiers.
func TestRefreshAfterScorecardEvaluation(t *testing.T) {
	f := newRollupFixture(t)
	refreshInPlace(t)
	f.seedExamples(time.Now().UTC())
	Changed(t.Context(), f.db, "repository")
	if got := f.derived("team", "platform")["goldShare"]; got != 0.0 {
		t.Fatalf("goldShare before grading = %v", got)
	}
	f.grade("api", "gold")
	ScorecardChanged(t.Context(), f.db, "repository-health")
	if got := f.derived("team", "platform")["goldShare"]; got != 50.0 {
		t.Errorf("goldShare after grading = %v, want 50", got)
	}
}

// TestRefreshWaitsForOneUnderWay checks a refresh asked for while another
// holds the blueprint waits for it, then reads what changed meanwhile.
func TestRefreshWaitsForOneUnderWay(t *testing.T) {
	f := newRollupFixture(t)
	refreshInPlace(t)
	previous := refreshLockWait
	refreshLockWait = 100 * time.Millisecond
	t.Cleanup(func() { refreshLockWait = previous })
	f.seedExamples(time.Now().UTC())

	lock, err := pglock.Take(t.Context(), f.db, 0, refreshLockKey, "repository")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Refresh(t.Context(), f.db, "repository"); err != ErrRefreshing {
		t.Errorf("a scheduled refresh beside one under way: %v, want ErrRefreshing", err)
	}
	done := make(chan struct{})
	started := time.Now()
	go func() {
		defer close(done)
		Changed(context.Background(), f.db, "tag")
	}()
	time.Sleep(350 * time.Millisecond)
	lock.Release(t.Context())
	<-done
	if waited := time.Since(started); waited < 350*time.Millisecond {
		t.Errorf("refreshed after %s, want it to wait for the one under way", waited)
	}
	if got := f.derived("repository", "api")["versionCount"]; got != 2.0 {
		t.Errorf("versionCount = %v, want it refreshed once the other let go", got)
	}
}

// TestScheduledRefreshCatchesUp checks the scheduled refresh brings back
// in line a value whose change no refresh followed.
func TestScheduledRefreshCatchesUp(t *testing.T) {
	f := newRollupFixture(t)
	refreshInPlace(t)
	f.seedExamples(time.Now().UTC())
	Changed(t.Context(), f.db, "repository")
	f.put("tag", "ui-2", "v0.1.0", map[string]any{"project": "ui"})
	if got := f.derived("repository", "ui")["versionCount"]; got != 0.0 {
		t.Fatalf("versionCount before the schedule = %v", got)
	}
	refreshAllBlueprints(t.Context(), f.db)
	if got := f.derived("repository", "ui")["versionCount"]; got != 1.0 {
		t.Errorf("versionCount after the schedule = %v, want 1", got)
	}
}

// TestRefreshBesideWrites runs refreshes while connections write, in
// each transaction, tags and several of the repositories the refreshes
// write, whose identifiers sort one way byte by byte and the other by the
// database's collation, so that locking in another order than writes do
// would deadlock. Neither may fail, and the last refresh holds the count.
func TestRefreshBesideWrites(t *testing.T) {
	f := newRollupFixture(t)
	refreshInPlace(t)
	f.seedExamples(time.Now().UTC())
	tag := f.schema("tag").Blueprint
	repositories := f.schema("repository").Blueprint
	names := []string{"Zeta", "alpha", "Beta", "gamma", "api"}

	var wg sync.WaitGroup
	errs := make(chan error, 200)
	for writer := range 4 {
		wg.Go(func() {
			for n := range 15 {
				var writes []Write
				for _, name := range names {
					writes = append(writes,
						Write{BlueprintID: tag.ID, Entity: blueprint.Entity{
							Identifier: fmt.Sprintf("%s-%d-%d", name, writer, n), Title: fmt.Sprintf("v%d.%d.0", writer, n),
							Relations: map[string]any{"project": name}, Properties: map[string]any{},
						}, Computed: map[string]any{"countsAsVersion": true}},
						Write{BlueprintID: repositories.ID, Entity: blueprint.Entity{
							Identifier: name, Title: fmt.Sprintf("%s %d %d", name, writer, n), Properties: map[string]any{}, Relations: map[string]any{},
						}})
				}
				if _, err := f.store.WriteAll(context.Background(), f.connection, writes); err != nil {
					errs <- err
				}
			}
		})
	}
	for range 8 {
		wg.Go(func() {
			if _, err := refreshInTurn(context.Background(), f.db, "repository"); err != nil {
				errs <- err
			}
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
	if _, err := Refresh(t.Context(), f.db, "repository"); err != nil {
		t.Fatal(err)
	}
	if got := f.derived("repository", "Zeta")["versionCount"]; got != 60.0 {
		t.Errorf("Zeta versionCount = %v, want 60", got)
	}
	if got := f.derived("repository", "api")["versionCount"]; got != 62.0 {
		t.Errorf("api versionCount = %v, want 62", got)
	}
}

// TestRefreshRetriesADeadlock checks a refresh that Postgres picks to break
// a deadlock tries its batch again. A transaction holds ui, the refresh
// locks api and waits for ui, then the transaction asks for api: the
// refresh, which has waited longest, is cancelled, and its batch's second
// try writes both.
func TestRefreshRetriesADeadlock(t *testing.T) {
	f := newRollupFixture(t)
	refreshInPlace(t)
	f.seedExamples(time.Now().UTC())
	f.refresh("repository")
	f.put("tag", "api-9", "v9.0.0", map[string]any{"project": "api"})
	f.put("tag", "ui-9", "v9.0.0", map[string]any{"project": "ui"})
	repositories := f.schema("repository").Blueprint
	lockRow := func(tx *gofrSQL.Tx, identifier string) error {
		_, err := tx.ExecContext(t.Context(), `SELECT 1 FROM entities WHERE blueprint_id = $1 AND identifier = $2 FOR UPDATE`, repositories.ID, identifier)
		return err
	}
	tx, err := f.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := lockRow(tx, "ui"); err != nil {
		t.Fatal(err)
	}

	refreshed := make(chan error, 1)
	go func() {
		_, _, err := f.store.refreshAll(context.Background(), f.schema("repository"))
		refreshed <- err
	}()
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		var waiting int
		if err := f.db.QueryRowContext(t.Context(), `
			SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock'`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the refresh never waited for ui")
		}
	}
	if err := lockRow(tx, "api"); err != nil {
		t.Fatalf("the transaction was cancelled (%v), want the refresh, which waited first, picked", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := <-refreshed; err != nil {
		t.Fatalf("refresh: %v, want its batch tried again", err)
	}
	if api, ui := f.derived("repository", "api")["versionCount"], f.derived("repository", "ui")["versionCount"]; api != 3.0 || ui != 1.0 {
		t.Errorf("versionCount api %v, ui %v; want 3 and 1", api, ui)
	}
}
