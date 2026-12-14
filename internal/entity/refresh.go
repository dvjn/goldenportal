package entity

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/lib/pq"
	"go.opentelemetry.io/otel/attribute"
	"gofr.dev/pkg/gofr"

	"github.com/dvjn/goldenportal/internal/blueprint"
	"github.com/dvjn/goldenportal/internal/pglock"
	"github.com/dvjn/goldenportal/internal/telemetry"
)

const (
	// RefreshScheduleEnv names the setting for when every blueprint's
	// rollups are refreshed in full, a cron expression,
	// DefaultRefreshSchedule unless set. Changes to what they read refresh
	// them in between; the schedule catches a change whose refresh was
	// lost, and moves time windows on.
	RefreshScheduleEnv     = "ROLLUP_REFRESH_SCHEDULE"
	DefaultRefreshSchedule = "0 * * * *"
)

// ErrRefreshing says another run is refreshing the blueprint's rollups.
var ErrRefreshing = errors.New("this blueprint's rollups are already being refreshed")

// Database is what refreshes run on: one of its connections holds a
// blueprint's lock from its first batch to its last, while the others do
// the work.
type Database interface {
	DB
	pglock.Lender
}

// afterRefresh follows up a refresh that changed a blueprint's rollups
// with what this package can't import, such as evaluating the scorecards
// that grade it. Register sets it.
var afterRefresh = func(context.Context, Database, string) {}

// Changed refreshes, after the change that calls it, the rollups that read
// the entities of the blueprints named, whose entities it created, changed
// or deleted: theirs and other blueprints'. It doesn't wait for them, and
// a db that can't lend a connection, as a transaction can't, refreshes
// nothing.
func Changed(ctx context.Context, db DB, blueprints ...string) {
	if len(blueprints) == 0 {
		return
	}
	changed := map[string]bool{}
	for _, name := range blueprints {
		changed[name] = true
	}
	queueReaders(ctx, db, func(ref Ref) bool { return ref.Scorecard == "" && changed[ref.Blueprint] })
}

// ScorecardChanged refreshes, after the evaluation that calls it, the
// rollups that read a scorecard's results.
func ScorecardChanged(ctx context.Context, db DB, scorecard string) {
	queueReaders(ctx, db, func(ref Ref) bool { return ref.Scorecard == scorecard })
}

// RefreshPublished refreshes the rollups of a blueprint just published,
// filling those it adds, and those that read its entities, once the
// publish commits.
func RefreshPublished(ctx *gofr.Context, identifier string) {
	Changed(ctx, ctx.SQL, identifier)
}

// queueReaders refreshes the rollups of each blueprint with one that reads
// what matches. A blueprint's rollups read its own entities too, as one
// is worked out for each.
func queueReaders(ctx context.Context, db DB, matches func(Ref) bool) {
	lender, ok := db.(Database)
	if !ok {
		return
	}
	specs, err := blueprint.Published(ctx, db)
	if err != nil {
		telemetry.Error(ctx, "rollups not refreshed", err)
		return
	}
	ladders, err := blueprint.Ladders(ctx, db)
	if err != nil {
		telemetry.Error(ctx, "rollups not refreshed", err)
		return
	}
	refreshSoon(ctx, lender, readers(specs, ladders, matches)...)
}

// readers lists the blueprints with a refreshed property reading what
// matches.
func readers(specs map[string]blueprint.Spec, ladders map[string]blueprint.Ladder, matches func(Ref) bool) []string {
	var names []string
	for _, identifier := range slices.Sorted(maps.Keys(specs)) {
		spec := specs[identifier]
		if !slices.ContainsFunc(spec.Properties, blueprint.Property.Refreshed) {
			continue
		}
		if matches(Ref{Blueprint: identifier}) {
			names = append(names, identifier)
			continue
		}
		s := Schema{Blueprint: spec, Blueprints: specs, Ladders: ladders}
		if slices.ContainsFunc(spec.Properties, func(prop blueprint.Property) bool {
			return prop.Refreshed() && slices.ContainsFunc(RefreshedReads(s, prop), matches)
		}) {
			names = append(names, identifier)
		}
	}

	return names
}

type pendingRefresh struct {
	ctx context.Context
	db  Database
}

// pending holds the blueprints waiting for their rollups to be refreshed.
// One worker refreshes them in turn, so a burst of changes holds one
// refresh's connections, and a blueprint changed again while it waits is
// refreshed once.
var pending struct {
	sync.Mutex
	blueprints map[string]pendingRefresh
	working    bool
}

// background runs work outside the change that asked for it; tests run it
// in place.
var background = func(work func()) { go work() }

// refreshSoon refreshes the named blueprints' rollups outside ctx. Each
// waits for a refresh already under way, which may have read data from
// before the change. Failures are logged and left to the next scheduled
// run.
func refreshSoon(ctx context.Context, db Database, names ...string) {
	if len(names) == 0 {
		return
	}
	pending.Lock()
	if pending.blueprints == nil {
		pending.blueprints = map[string]pendingRefresh{}
	}
	for _, name := range names {
		pending.blueprints[name] = pendingRefresh{ctx: telemetry.Resume(context.Background(), ctx), db: db}
	}
	if pending.working {
		pending.Unlock()
		return
	}
	pending.working = true
	pending.Unlock()

	background(func() {
		for {
			name, next, ok := takePending()
			if !ok {
				return
			}
			// refreshInTurn logs how it went and is bounded in time, so the
			// worker carries on to the next.
			if _, err := refreshInTurn(next.ctx, next.db, name); errors.Is(err, ErrRefreshing) {
				requeue(name, next)
			}
		}
	})
}

// requeue waits again for a refresh under way, rather than leave the
// change it may have missed to the next scheduled run.
func requeue(name string, next pendingRefresh) {
	telemetry.Info(next.ctx, "rollup refresh waits again for one under way", telemetry.Blueprint.String(name))
	pending.Lock()
	defer pending.Unlock()
	if _, ok := pending.blueprints[name]; !ok {
		pending.blueprints[name] = next
	}
}

// takePending takes a waiting blueprint, or stops the worker when none is.
func takePending() (string, pendingRefresh, bool) {
	pending.Lock()
	defer pending.Unlock()
	for name, next := range pending.blueprints {
		delete(pending.blueprints, name)
		return name, next, true
	}
	pending.working = false

	return "", pendingRefresh{}, false
}

// Refresh works out every rollup of a blueprint's entities and stores
// those that changed. It gives up with ErrRefreshing when they're already
// being refreshed, as the scheduled runs do.
func Refresh(ctx context.Context, db Database, identifier string) (Refreshed, error) {
	return runRefresh(ctx, db, identifier, 0)
}

// refreshInTurn is Refresh after any refresh already under way, which may
// have read data from before the change. It gives up with ErrRefreshing
// after refreshLockWait, and with the context after refreshTimeout.
func refreshInTurn(ctx context.Context, db Database, identifier string) (Refreshed, error) {
	ctx, cancel := context.WithTimeout(ctx, refreshTimeout)
	defer cancel()

	return runRefresh(ctx, db, identifier, refreshLockWait)
}

const refreshTimeout = 10 * time.Minute

// refreshLockWait bounds the wait for a refresh under way; tests shorten it.
var refreshLockWait = time.Minute

const refreshLockKey = `hashtext('rollup-refresh:' || $1)`

// Refreshed is what a refresh did: how many entities it worked out, and
// how many it wrote because their values changed.
type Refreshed struct {
	Read, Written int
}

// refreshes bounds this instance's runs, each holding two connections.
var refreshes = make(chan struct{}, 2)

func runRefresh(ctx context.Context, db Database, identifier string, wait time.Duration) (counts Refreshed, err error) {
	ctx, span := telemetry.Start(ctx, "refresh rollups", telemetry.Blueprint.String(identifier))
	started := time.Now()
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("refresh panicked: %v", r)
		}
		attrs := []attribute.KeyValue{telemetry.Items.Int(counts.Read), telemetry.Written.Int(counts.Written)}
		span.SetAttributes(attrs...)
		attrs = append(attrs, telemetry.Duration.Int64(time.Since(started).Milliseconds()))
		switch {
		case errors.Is(err, ErrRefreshing):
			telemetry.Debug(ctx, "rollups already being refreshed")
			span.End()
			return
		case err != nil:
			telemetry.Error(ctx, "rollups not refreshed", err, attrs...)
		default:
			telemetry.Info(ctx, "rollups refreshed", attrs...)
		}
		telemetry.End(span, err)
	}()

	select {
	case refreshes <- struct{}{}:
	case <-ctx.Done():
		return Refreshed{}, ctx.Err()
	}
	defer func() { <-refreshes }()

	// The driver closes a cancelled connection, which frees its lock only later.
	lockCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), wait+10*time.Second)
	defer cancel()
	lock, err := pglock.Take(lockCtx, db, wait, refreshLockKey, identifier)
	if errors.Is(err, pglock.ErrBusy) {
		return Refreshed{}, ErrRefreshing
	}
	if err != nil {
		return Refreshed{}, err
	}
	defer lock.Release(ctx)

	// Read under the lock, so a refresh that waited works out the
	// definitions published while it waited.
	specs, err := blueprint.Published(ctx, db)
	if err != nil {
		return Refreshed{}, err
	}
	spec, ok := specs[identifier]
	if !ok {
		return Refreshed{}, nil
	}
	ladders, err := blueprint.Ladders(ctx, db)
	if err != nil {
		return Refreshed{}, err
	}
	counts.Read, counts.Written, err = NewStore(db).refreshAll(ctx, Schema{Blueprint: spec, Blueprints: specs, Ladders: ladders})
	if err != nil || counts.Written == 0 {
		return counts, err
	}
	afterRefresh(ctx, db, identifier)
	// Rollups reading these ones, which can't loop back here.
	refreshSoon(ctx, db, readers(specs, ladders, func(ref Ref) bool {
		prop, ok := spec.Property(ref.Property)
		return ref.Blueprint == identifier && ok && prop.Refreshed()
	})...)

	return counts, nil
}

// refreshAllBlueprints refreshes the rollups of every blueprint with any
// not already being refreshed.
func refreshAllBlueprints(ctx context.Context, db Database) {
	specs, err := blueprint.Published(ctx, db)
	if err != nil {
		telemetry.Error(ctx, "list blueprints to refresh", err)
		return
	}
	for _, identifier := range slices.Sorted(maps.Keys(specs)) {
		if slices.ContainsFunc(specs[identifier].Properties, blueprint.Property.Refreshed) {
			// Refresh logs how it went.
			_, _ = Refresh(ctx, db, identifier)
		}
	}
}

// refreshJob refreshes every blueprint's rollups on the schedule.
func refreshJob(ctx *gofr.Context) {
	if db, ok := ctx.SQL.(Database); ok {
		refreshAllBlueprints(ctx, db)
	}
}

// refreshAtStart refreshes every blueprint's rollups in the background,
// for changes whose refresh a restart lost.
func refreshAtStart(ctx *gofr.Context) error {
	db, ok := ctx.SQL.(Database)
	if !ok {
		return nil
	}
	detached := telemetry.Resume(context.Background(), ctx)
	background(func() { refreshAllBlueprints(detached, db) })

	return nil
}

// isDeadlock reports whether Postgres cancelled a statement to break a
// deadlock, after which it can run again.
func isDeadlock(err error) bool {
	var pqErr *pq.Error
	return errors.As(err, &pqErr) && pqErr.Code == "40P01"
}
