package connection

import (
	"context"
	"slices"
	"sync"
	"time"

	"github.com/lib/pq"
	"gofr.dev/pkg/gofr"

	"github.com/dvjn/goldenportal/internal/blueprint"
	"github.com/dvjn/goldenportal/internal/configdoc"
	"github.com/dvjn/goldenportal/internal/telemetry"
)

// EmptyProperty is a stored property a source maps that no entity of its
// blueprint has a value for, with the expression that gave nothing.
type EmptyProperty struct {
	Property   string `json:"property"`
	Expression string `json:"expression"`
}

// mappedProperty is a stored property a source maps, by its blueprint's row.
type mappedProperty struct{ blueprintID, property, expression string }

// storedProperty reports whether the blueprint keeps id with an entity's
// stored values: relations and what the portal works out are kept apart.
func storedProperty(spec blueprint.Spec, id string) bool {
	i := slices.IndexFunc(spec.Properties, func(p blueprint.Property) bool { return p.ID == id })
	return i >= 0 && !spec.Properties[i].Derived() && !spec.Properties[i].IsRelation()
}

// mappedStored lists the stored properties the connection's sources map.
func (s Spec) mappedStored(published map[string]blueprint.Spec) []mappedProperty {
	var out []mappedProperty
	for _, m := range s.sources {
		spec, ok := published[m.Blueprint]
		if !ok || spec.ID == "" {
			continue
		}
		for _, field := range m.Entity.Properties {
			if storedProperty(spec, field.ID) {
				out = append(out, mappedProperty{spec.ID, field.ID, field.Expression})
			}
		}
	}

	return out
}

// emptyPair is a property of a blueprint, by its row.
type emptyPair struct{ blueprintID, property string }

// probeEmptySQL keeps the properties without a value on any of the first
// few entities of their blueprint, of blueprints with entities. Both reads
// walk the blueprint's index, so each stops within its own blueprint's
// rows, and a property most entities have is found at once.
const probeEmptySQL = `
	SELECT m.blueprint_id, m.property FROM unnest($1::text[], $2::text[]) AS m (blueprint_id, property)
	WHERE (SELECT e.id FROM entities e WHERE e.blueprint_id = m.blueprint_id::uuid ORDER BY e.blueprint_id, e.id LIMIT 1) IS NOT NULL
		AND NOT EXISTS (
			SELECT 1 FROM (
				SELECT e.properties FROM entities e WHERE e.blueprint_id = m.blueprint_id::uuid ORDER BY e.blueprint_id, e.id LIMIT 100
			) first WHERE first.properties -> m.property <> '[]'
		)`

// scanEmptySQL keeps the properties no entity of their blueprint has a
// value for. Each stops at the first entity that has one, so only an empty
// property reads all its blueprint's rows.
const scanEmptySQL = `
	SELECT m.blueprint_id, m.property FROM unnest($1::text[], $2::text[]) AS m (blueprint_id, property)
	WHERE (SELECT true FROM entities e WHERE e.blueprint_id = m.blueprint_id::uuid AND e.properties -> m.property <> '[]' LIMIT 1) IS NULL`

// findEmpty gives which of mapped no entity of their blueprint has a value
// for, of blueprints with entities. Values are never null, which writes
// drop, so a property is empty when no entity has its key with anything
// but an empty list under it: a list the source found nothing for is as
// empty as a missing one, while an empty string or object is a value. It
// takes two statements however many properties: a cheap probe, then a scan
// of what the probe didn't find.
func findEmpty(ctx context.Context, db TxDB, mapped []mappedProperty) (map[emptyPair]bool, error) {
	if len(mapped) == 0 {
		return nil, nil
	}
	var blueprints, properties []string
	for _, m := range mapped {
		blueprints, properties = append(blueprints, m.blueprintID), append(properties, m.property)
	}
	unfound, err := emptyPairs(ctx, db, probeEmptySQL, blueprints, properties)
	if err != nil || len(unfound) == 0 {
		return unfound, err
	}
	blueprints, properties = blueprints[:0], properties[:0]
	for p := range unfound {
		blueprints, properties = append(blueprints, p.blueprintID), append(properties, p.property)
	}

	tx, err := db.Begin()
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	// Left to itself, the planner reads a large blueprint's rows by scanning
	// the whole table, every blueprint's rows; a bitmap scan of the
	// blueprint's index reads only its own.
	if _, err := tx.ExecContext(ctx, `SET LOCAL enable_seqscan = off; SET LOCAL enable_indexscan = off`); err != nil {
		return nil, err
	}

	return emptyPairs(ctx, tx, scanEmptySQL, blueprints, properties)
}

// emptyPairs runs a probe or scan query and gives the blueprint and
// property pairs it found empty.
func emptyPairs(ctx context.Context, db configdoc.DB, query string, blueprints, properties []string) (map[emptyPair]bool, error) {
	rows, err := db.QueryContext(ctx, query, pq.Array(blueprints), pq.Array(properties))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[emptyPair]bool{}
	for rows.Next() {
		var p emptyPair
		if err := rows.Scan(&p.blueprintID, &p.property); err != nil {
			return nil, err
		}
		out[p] = true
	}

	return out, rows.Err()
}

// recordEmpty finds which stored properties the connection's sources map
// no entity of their blueprint has a value for, once a run has written, and replaces
// what its last run found with them.
func recordEmpty(ctx context.Context, db TxDB, connectionID string, spec Spec, published map[string]blueprint.Spec) error {
	mapped := spec.mappedStored(published)
	empty, err := findEmpty(ctx, db, mapped)
	if err != nil {
		return err
	}
	var blueprints, properties, expressions []string
	for _, m := range mapped {
		if empty[emptyPair{m.blueprintID, m.property}] {
			blueprints, properties, expressions = append(blueprints, m.blueprintID), append(properties, m.property), append(expressions, m.expression)
		}
	}
	_, err = db.ExecContext(ctx, recordEmptySQL, connectionID, pq.Array(blueprints), pq.Array(properties), pq.Array(expressions))

	return err
}

// recordEmptySQL replaces a connection's empty properties.
const recordEmptySQL = `
	WITH empty AS (
		SELECT DISTINCT e.blueprint_id::uuid AS blueprint_id, e.property, e.expression
		FROM unnest($2::text[], $3::text[], $4::text[]) AS e (blueprint_id, property, expression)
	), cleared AS (
		DELETE FROM empty_properties p
		WHERE p.connection_id = $1 AND (p.blueprint_id, p.property, p.expression) NOT IN (SELECT * FROM empty)
	)
	INSERT INTO empty_properties (connection_id, blueprint_id, property, expression)
	SELECT $1, blueprint_id, property, expression FROM empty
	ON CONFLICT DO NOTHING`

// pushCheckEvery is the least time between the checks pushes make for a
// connection, since a busy one may push many times a minute and an empty
// property reads all its blueprint's rows. Syncs check every time, and
// recheckEmpty clears what a push left behind.
const pushCheckEvery = 15 * time.Minute

// emptyCheckTimeout bounds a check made after a push, which runs once the
// push is answered.
const emptyCheckTimeout = time.Minute

// pushChecks is when this process last checked each connection after a
// push. Each process keeping its own only checks a little more often.
var pushChecks = struct {
	sync.Mutex
	at map[string]time.Time
}{at: map[string]time.Time{}}

// recordEmptyAfterPush is recordEmpty, at most once every pushCheckEvery
// for a connection, in the background, so it neither delays the push's
// answer nor fails it.
func recordEmptyAfterPush(ctx context.Context, db TxDB, connectionID string, spec Spec, published map[string]blueprint.Spec) {
	pushChecks.Lock()
	if time.Since(pushChecks.at[connectionID]) < pushCheckEvery {
		pushChecks.Unlock()
		return
	}
	pushChecks.at[connectionID] = time.Now()
	pushChecks.Unlock()

	background(func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), emptyCheckTimeout)
		defer cancel()
		if err := recordEmpty(ctx, db, connectionID, spec, published); err != nil {
			telemetry.Error(ctx, "check for empty properties", err)
		}
	})
}

// EmptyCheckSchedule is how often stored empty properties are checked
// again, as a cron expression, so one clears even when the connection that
// found it doesn't run again, as a quiet push connection may not.
const EmptyCheckSchedule = "53 * * * *"

func recheckEmptyJob(ctx *gofr.Context) {
	if err := recheckEmpty(ctx, ctx.SQL); err != nil {
		telemetry.Error(ctx, "check empty properties again", err)
	}
}

// recheckEmpty checks the stored empty properties again, and drops those
// an entity now has a value for, whose blueprint has none, or that a published
// connection's source no longer maps as a stored property with the same
// expression. It reads only what was found empty.
func recheckEmpty(ctx context.Context, db TxDB) error {
	type flag struct {
		connectionID, connection string
		mappedProperty
	}
	rows, err := db.QueryContext(ctx, `
		SELECT p.connection_id, c.identifier, p.blueprint_id, p.property, p.expression
		FROM empty_properties p JOIN config_documents c ON c.id = p.connection_id`)
	if err != nil {
		return err
	}
	defer rows.Close()
	var flags []flag
	for rows.Next() {
		var f flag
		if err := rows.Scan(&f.connectionID, &f.connection, &f.blueprintID, &f.property, &f.expression); err != nil {
			return err
		}
		flags = append(flags, f)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if len(flags) == 0 {
		return nil
	}

	sources, err := configdoc.NewStore(db, Name).PublishedSources(ctx)
	if err != nil {
		return err
	}
	published, err := blueprint.Published(ctx, db)
	if err != nil {
		return err
	}
	mapped := map[string][]mappedProperty{}
	for id, source := range sources {
		spec, _ := Parse(source)
		spec.AddSources(published)
		mapped[id] = spec.mappedStored(published)
	}
	var live []mappedProperty
	isLive := make([]bool, len(flags))
	for i, f := range flags {
		if slices.Contains(mapped[f.connection], f.mappedProperty) {
			live, isLive[i] = append(live, f.mappedProperty), true
		}
	}
	empty, err := findEmpty(ctx, db, live)
	if err != nil {
		return err
	}

	var connections, blueprints, properties, expressions []string
	for i, f := range flags {
		if !isLive[i] || !empty[emptyPair{f.blueprintID, f.property}] {
			connections, blueprints = append(connections, f.connectionID), append(blueprints, f.blueprintID)
			properties, expressions = append(properties, f.property), append(expressions, f.expression)
		}
	}
	if len(connections) == 0 {
		return nil
	}
	_, err = db.ExecContext(ctx, `
		DELETE FROM empty_properties p
		WHERE (p.connection_id, p.blueprint_id, p.property, p.expression) IN (
			SELECT d.connection_id::uuid, d.blueprint_id::uuid, d.property, d.expression
			FROM unnest($1::text[], $2::text[], $3::text[], $4::text[]) AS d (connection_id, blueprint_id, property, expression)
		)`, pq.Array(connections), pq.Array(blueprints), pq.Array(properties), pq.Array(expressions))

	return err
}

// emptyKey is a connection's sources on one blueprint, by identifiers.
type emptyKey struct{ connection, blueprint string }

// emptyProperties is what each connection's latest check found empty.
func emptyProperties(ctx context.Context, db configdoc.DB) (map[emptyKey][]EmptyProperty, error) {
	rows, err := db.QueryContext(ctx, `
		SELECT c.identifier, b.identifier, p.property, p.expression
		FROM empty_properties p
		JOIN config_documents c ON c.id = p.connection_id
		JOIN config_documents b ON b.id = p.blueprint_id
		ORDER BY p.property, p.expression`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[emptyKey][]EmptyProperty{}
	for rows.Next() {
		var (
			k emptyKey
			e EmptyProperty
		)
		if err := rows.Scan(&k.connection, &k.blueprint, &e.Property, &e.Expression); err != nil {
			return nil, err
		}
		out[k] = append(out[k], e)
	}

	return out, rows.Err()
}

// emptyIn is what of found the source still maps as it did, to a property
// the blueprint still stores, so a source or property changed since the
// last check stops showing what it found at once.
func emptyIn(spec blueprint.Spec, src blueprint.Source, found []EmptyProperty) []EmptyProperty {
	out := []EmptyProperty{}
	for _, e := range found {
		if storedProperty(spec, e.Property) && slices.ContainsFunc(src.Entity.Properties, func(p blueprint.SourceProperty) bool {
			return p.ID == e.Property && p.Expression == e.Expression
		}) {
			out = append(out, e)
		}
	}

	return out
}
