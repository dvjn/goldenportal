package entity

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/lib/pq"

	"github.com/dvjn/goldenportal/internal/blueprint"
	"github.com/dvjn/goldenportal/internal/telemetry"
	"github.com/dvjn/goldenportal/internal/widget"
)

// Outer is a filter value standing for a field of the entity a rollup is
// for, by its path: what $entity and $entity.<property> are in a rollup's
// query. It compiles to SQL on that entity's row, so one statement works
// out the rollup of every entity.
type Outer struct{ Path string }

// parentAlias aliases the entity a rollup is for, apart from the e every
// query of entities uses.
const parentAlias = "parent"

func isOuter(value any) bool {
	_, ok := value.(Outer)
	return ok
}

// checkOuter reports a condition comparing with $entity in a way a rollup
// can't: anything but one value compared as equal, greater or less.
func (c *compiler) checkOuter(f Filter) error {
	compared := slices.Contains([]string{OpEq, OpNe, OpGt, OpGte, OpLt, OpLte}, f.Op)
	if !isOuter(f.Value) && !slices.ContainsFunc(f.Values, isOuter) || compared && f.Values == nil && c.outer != nil {
		return nil
	}

	return fmt.Errorf("%s on %s can't compare with $entity; compare it with eq, ne, gt, gte, lt or lte", f.Op, f.Property)
}

// outerField reads a field of the entity a rollup is for, which must hold
// one value.
func (c *compiler) outerField(outer Outer) (field, error) {
	fld, err := c.reader().read(c.outer.spec, c.outer.alias, outer.Path, 0)
	if err != nil {
		return field{}, fmt.Errorf("$entity.%s: %w", outer.Path, err)
	}
	if fld.many || fld.kind == "object" {
		return field{}, fmt.Errorf("$entity.%s holds a list or an object, which a rollup can't compare with", outer.Path)
	}

	return fld, nil
}

// equalsOuter matches a field equal to one of the entity a rollup is for,
// or for lists and many-relations, holding it. On the entity's own jsonb
// it's a containment, which the GIN index answers for each entity.
func (c *compiler) equalsOuter(fld field, outer Outer) (string, error) {
	pf, err := c.outerField(outer)
	if err != nil {
		return "", err
	}
	switch {
	case fld.jsonb != "":
		value := pf.json()
		if fld.many {
			value = "jsonb_build_array(" + value + ")"
		}
		return "(" + fld.jsonb + " @> jsonb_build_object(" + quoteLiteral(fld.key) + ", " + value + "))", nil
	case fld.column && fld.kind == kindDate:
		if pf.kind != kindDate {
			return "", fmt.Errorf("%s is a date, and $entity.%s isn't", fld.title, outer.Path)
		}
		return "(" + fld.value + " = " + pf.time() + ")", nil
	case fld.column && (fld.kind == "integer" || fld.kind == "number"):
		return "(" + fld.number() + " = " + pf.number() + ")", nil
	case fld.column:
		return "(" + textOf(fld) + " = " + textOf(pf) + ")", nil
	case fld.many:
		return "(" + fld.value + " @> jsonb_build_array(" + pf.json() + "))", nil
	}

	return "(" + fld.json() + " = " + pf.json() + ")", nil
}

// compareOuter compares a number or date with one of the entity a rollup
// is for.
func (c *compiler) compareOuter(fld field, f Filter, outer Outer, operator string) (string, error) {
	pf, err := c.outerField(outer)
	if err != nil {
		return "", err
	}
	number := func(kind string) bool { return kind == "number" || kind == "integer" }
	switch {
	case number(fld.kind) && number(pf.kind):
		return "(" + fld.number() + " " + operator + " " + pf.number() + ")", nil
	case fld.kind == kindDate && pf.kind == kindDate:
		return "(" + fld.time() + " " + operator + " " + pf.time() + ")", nil
	}

	return "", fmt.Errorf("%s on %s compares numbers or dates, and $entity.%s isn't the same kind", f.Op, f.Property, outer.Path)
}

// outerValues are what a rollup's filters compare with: $entity, and
// $entity.<name> for each field of the entity they name.
func outerValues(r *blueprint.Rollup) map[string][]any {
	values := map[string][]any{widget.ValueEntity: {Outer{Path: "identifier"}}}
	for _, f := range r.Filters() {
		for _, name := range widget.FilterEntityRefs(f) {
			values[widget.ValueEntity+"."+name] = []any{Outer{Path: name}}
		}
	}

	return values
}

// rolledUp is how a rollup's SQL comes out: jsonb to store as it is, or
// for a date's min or max, a timestamp to write in the date's format.
type rolledUp struct {
	sql string
	// date is the format a timestamp is stored in, or "" to store the
	// value as it is.
	date string
	// grouped, in place of sql, works the rollup out for a batch's
	// entities at once: a query giving key, the identifier of each with
	// related entities, and v, its value. empty is the value of one with
	// none, or "" for nothing to store.
	grouped, empty string
}

// groupRollups says whether rollups of the entities related to the one
// they're for are worked out in one grouped scan per batch; tests turn it
// off to compare with a subquery per entity.
var groupRollups = true

// rollupBatch names the batch of entities a refresh reads. A grouped
// rollup reads every entity of the blueprint it queries that meets the
// rest of its filter, and keeps those related to the batch's: one pass
// per batch costs less than probing the relations index once per entity.
const rollupBatch = "batch"

// rollup is SQL for a rollup's value for the entity aliased parentAlias, a
// scalar subquery giving jsonb, null for nothing to store, or when the
// rollup reads the entities related to it, a grouped query of the batch's
// values. s is the blueprint the rollup is on. Its arguments add to c's.
func (c *compiler) rollup(s Schema, prop blueprint.Property) (rolledUp, error) {
	r := prop.Rollup
	target, ok := s.Blueprints[r.Query.Blueprint]
	if r.Query.Blueprint == s.Blueprint.Identifier {
		target, ok = s.Blueprint, true
	}
	if !ok {
		return rolledUp{}, fmt.Errorf("%s rolls up %s, which isn't published", prop.ID, r.Query.Blueprint)
	}
	values := outerValues(r)
	f, share := widget.BindData(r.Query.Filter, values), widget.BindData(r.Share, values)
	// Each form adds arguments of its own, and only the one used numbers
	// into the statement. A rollup that doesn't compile adds none, so the
	// rest of the statement still numbers its own right.
	form := func(reads refs) *compiler {
		return &compiler{
			spec: target, specs: s.Blueprints, ladders: s.Ladders, strict: c.strict, args: slices.Clone(c.args),
			outer: &outerScope{spec: s.Blueprint, alias: parentAlias}, reads: reads,
		}
	}
	read := refs{}
	each := form(read)
	value, err := each.rolledUp(target, r, f, share, nil)
	for ref := range read {
		c.reads.add(ref)
	}
	if err != nil {
		return rolledUp{}, err
	}
	relation, rest, ok := relatedToParent(target, f)
	// A scorecard's results are read by the entity they're of, so a rollup
	// reading them keeps to a subquery for each.
	if ok && groupRollups && !containsOuter(share) && !slices.ContainsFunc(sortedRefs(read), func(ref Ref) bool { return ref.Scorecard != "" }) {
		all := form(nil)
		if grouped, err := all.rolledUp(target, r, rest, share, &relation); err == nil {
			grouped.grouped, grouped.sql = grouped.sql, ""
			// Counting none is 0, where the other ops have nothing to store.
			if op, _ := r.Op(); op == widget.OpCount || op == widget.OpDistinct {
				grouped.empty = "'0'::jsonb"
			}
			c.args = all.args
			return grouped, nil
		}
	}
	c.args = each.args

	return value, nil
}

// rolledUp is SQL for a rollup of target's entities meeting f, with share
// bound: for the entity aliased parentAlias, or with relation, grouped by
// the entities of the batch it relates them to.
func (rc *compiler) rolledUp(target blueprint.Spec, r *blueprint.Rollup, f, share *Filter, relation *blueprint.Property) (rolledUp, error) {
	where := "e.blueprint_id = " + BlueprintID(target)
	if f != nil {
		condition, err := rc.compile(*f, 1)
		if err != nil {
			return rolledUp{}, err
		}
		where += " AND " + condition
	}
	var key, keys string
	if relation != nil {
		key, keys = relatedKey(*relation)
		where += " AND " + key + " IN (SELECT identifier FROM " + rollupBatch + ")"
	}
	of := func(value string) string {
		if relation != nil {
			return "SELECT " + key + " AS key, " + value + " AS v" + rc.from() + keys + " WHERE " + where + " GROUP BY " + key
		}
		return "(SELECT " + value + rc.from() + " WHERE " + where + ")"
	}

	op, path := r.Op()
	switch op {
	case blueprint.OpLatest:
		fld, err := rc.field(path)
		if err != nil {
			return rolledUp{}, err
		}
		by, err := rc.field(r.By)
		if err != nil {
			return rolledUp{}, err
		}
		if by.many || (by.kind != kindDate && by.kind != "number" && by.kind != "integer") {
			return rolledUp{}, fmt.Errorf("by says which entity is the latest by a date or number, and %s is neither", r.By)
		}
		order := by.sortKey() + " DESC NULLS LAST, e.identifier DESC"
		if relation != nil {
			return rolledUp{sql: "SELECT DISTINCT ON (" + key + ") " + key + " AS key, " + fld.json() + " AS v" + rc.from() + keys +
				" WHERE " + where + " ORDER BY " + key + ", " + order}, nil
		}
		return rolledUp{sql: "(SELECT " + fld.json() + rc.from() + " WHERE " + where + " ORDER BY " + order + " LIMIT 1)"}, nil
	case widget.OpMin, widget.OpMax:
		fld, err := rc.field(path)
		if err != nil {
			return rolledUp{}, err
		}
		if dated(op, fld) {
			format := "date-time"
			if fld.prop != nil && fld.prop.Format == "date" {
				format = "date"
			}
			return rolledUp{sql: of("to_jsonb(" + op + "(" + fld.time() + "))"), date: format}, nil
		}
	}
	aggregate, err := aggregateSQL(rc, Aggregate{Op: op, Path: path, Share: share})
	if err != nil {
		return rolledUp{}, err
	}
	if op == widget.OpCount || op == widget.OpDistinct {
		return rolledUp{sql: of("to_jsonb(" + aggregate + ")")}, nil
	}

	return rolledUp{sql: of("to_jsonb((" + aggregate + ")::float8)")}, nil
}

// relatedToParent finds in a rollup's filter, alone or among those it ANDs,
// a relation of target's compared with $entity, and the rest of the
// filter, nil for none. When nothing else compares with $entity, the
// rollup can be worked out for many entities at once, grouped by the
// relation.
func relatedToParent(target blueprint.Spec, f *Filter) (blueprint.Property, *Filter, bool) {
	if f == nil || len(f.Or) > 0 {
		return blueprint.Property{}, nil, false
	}
	parts := []Filter{*f}
	if len(f.And) > 0 {
		parts = f.And
	}
	at := slices.IndexFunc(parts, func(part Filter) bool {
		prop, ok := target.Property(part.Property)
		outer, isOuter := part.Value.(Outer)
		return ok && prop.IsRelation() && prop.Lookup == "" && part.Op == OpEq && isOuter && outer.Path == "identifier" &&
			part.Values == nil && part.ValuesFrom == "" && len(part.And) == 0 && len(part.Or) == 0 && part.Not == nil
	})
	if at < 0 {
		return blueprint.Property{}, nil, false
	}
	relation, _ := target.Property(parts[at].Property)
	rest := slices.Delete(slices.Clone(parts), at, at+1)
	if slices.ContainsFunc(rest, func(part Filter) bool { return containsOuter(&part) }) {
		return blueprint.Property{}, nil, false
	}
	switch len(rest) {
	case 0:
		return relation, nil, true
	case 1:
		return relation, &rest[0], true
	}

	return relation, &Filter{And: rest}, true
}

// containsOuter reports whether a filter compares with $entity anywhere.
func containsOuter(f *Filter) bool {
	if f == nil {
		return false
	}
	if isOuter(f.Value) || slices.ContainsFunc(f.Values, isOuter) || containsOuter(f.Not) {
		return true
	}

	return slices.ContainsFunc(append(slices.Clone(f.And), f.Or...), func(part Filter) bool { return containsOuter(&part) })
}

// relatedKey is SQL for the identifiers an entity, e, relates to through
// relation, as key, and what it adds to the FROM to read them. They're the
// entities a containment of $entity matches: the one a relation names,
// or each one a many-relation lists, once however often it's listed, and
// no other kind of value.
func relatedKey(relation blueprint.Property) (key, from string) {
	value := "e.relations -> " + quoteLiteral(relation.ID)
	if !relation.Many {
		return "(CASE WHEN jsonb_typeof(" + value + ") = 'string' THEN " + value + " #>> '{}' END)", ""
	}

	return "k.key", "\n\tCROSS JOIN LATERAL (SELECT DISTINCT item #>> '{}' AS key FROM jsonb_array_elements(CASE WHEN jsonb_typeof(" +
		value + ") = 'array' THEN " + value + " END) item WHERE jsonb_typeof(item) = 'string') k"
}

// store is the value to store of what the rollup's SQL gave, or nil for
// nothing.
func (r rolledUp) store(raw []byte) (any, error) {
	var value any
	if raw == nil {
		return nil, nil
	}
	if err := json.Unmarshal(raw, &value); err != nil {
		return nil, err
	}
	text, ok := value.(string)
	if r.date == "" || !ok {
		return value, nil
	}
	at, err := time.Parse(time.RFC3339Nano, text)
	if err != nil {
		return nil, err
	}
	if r.date == "date" {
		return at.UTC().Format(time.DateOnly), nil
	}

	return at.UTC().Format(time.RFC3339Nano), nil
}

// CheckRollup reports whether a rollup on s's blueprint works out: what its
// query and op read are fields its blueprint has, of the kind the op
// takes, and a type written for min, max or latest is the type of the
// value at their path.
func CheckRollup(s Schema, prop blueprint.Property) error {
	c := s.compiler(true)
	if _, err := c.rollup(s, prop); err != nil {
		return err
	}
	op, path := prop.Rollup.Op()
	if blueprint.RollupType(op) != "" || prop.Type == "" {
		return nil
	}
	resolved, ok := c.reader().rollupValue(s.Blueprint, prop)
	if !ok {
		return nil
	}
	if !sameType(prop, resolved) {
		return fmt.Errorf("%s of %s gives %s, so leave type out or write %s", op, path, describeType(resolved), writeType(resolved))
	}

	return nil
}

// sameType reports whether a written type fits the value it's of: the same
// type and format, or a number for an integer.
func sameType(written, value blueprint.Property) bool {
	if written.Type == "number" && value.Type == "integer" {
		return true
	}

	return written.Type == value.Type && written.Format == value.Format
}

func describeType(prop blueprint.Property) string {
	if prop.Format != "" {
		return prop.Format
	}

	return prop.Type
}

func writeType(prop blueprint.Property) string {
	if prop.Format != "" {
		return "type: " + prop.Type + " with format: " + prop.Format
	}

	return "type: " + prop.Type
}

// rollupValue is the property a rollup of spec's without a type takes its
// type from: what its min, max or latest reads, as seen from the
// blueprint it queries. Rollups reading rollups without one are typed a
// few deep, since the chain may loop until publishing refuses it.
func (r reader) rollupValue(spec blueprint.Spec, prop blueprint.Property) (blueprint.Property, bool) {
	op, path := prop.Rollup.Op()
	if path == "" || blueprint.RollupType(op) != "" || r.typing >= maxTyping {
		return blueprint.Property{}, false
	}
	target, ok := r.specs[prop.Rollup.Query.Blueprint]
	if prop.Rollup.Query.Blueprint == spec.Identifier {
		target, ok = spec, true
	}
	if !ok {
		return blueprint.Property{}, false
	}
	inner := reader{specs: r.specs, ladders: r.ladders, typing: r.typing + 1}
	fld, err := inner.read(target, "e", path, 0)
	if err != nil {
		return blueprint.Property{}, false
	}
	typed := blueprint.Property{ID: prop.ID}
	switch {
	case fld.prop != nil && fld.prop.Type != "" && !fld.prop.IsRelation() && !fld.prop.IsScorecard() && fld.kind != kindTier:
		typed.Type, typed.Format, typed.Items = fld.prop.Type, fld.prop.Format, fld.prop.Items
	case fld.kind == kindDate:
		typed.Type, typed.Format = "string", "date-time"
	case fld.kind == "relation" && fld.many:
		typed.Type, typed.Items = "array", &blueprint.Items{Type: "string"}
	case fld.kind == "relation", fld.kind == kindTier:
		typed.Type = "string"
	case fld.kind == "":
		return blueprint.Property{}, false
	default:
		typed.Type = fld.kind
	}

	return typed, true
}

// maxTyping caps how many rollups deep a type is looked for.
const maxTyping = 3

// typed is prop with the type of the value its rollup takes, when it
// doesn't say.
func (r reader) typed(spec blueprint.Spec, prop blueprint.Property) blueprint.Property {
	if prop.Rollup == nil || prop.Type != "" {
		return prop
	}
	if value, ok := r.rollupValue(spec, prop); ok {
		prop.Type, prop.Format, prop.Items = value.Type, value.Format, value.Items
	}

	return prop
}

// rollupPlan is the statements refreshing a blueprint's rollups: one
// reading a batch of its entities with each rollup's value, and the
// rollups' properties in the order it gives them.
type rollupPlan struct {
	spec  blueprint.Spec
	props []blueprint.Property
	read  string
	args  []any
	// after and limit are where read takes the identifier a batch starts
	// after and how many it reads.
	after, limit int
	values       []rolledUp
	// computes says read also gives each entity's own data, then the
	// values of lookups, for the computes reading rollups or lookups,
	// which are worked out once the rollups are.
	computes bool
	lookups  []string
	// order is the computes in the order they're worked out.
	order []blueprint.ComputeStep
	// broken are the rollups and lookups that don't compile, which store
	// or give nothing.
	broken []error
}

// compileRollups writes the refresh of s's blueprint's rollups, with read
// empty when it has none. Paths and filters were checked when published,
// but what they read may have changed since, as when the blueprint a
// rollup queries drops a property or isn't published yet: such a rollup
// is left out, so it reads empty, and the others still refresh.
func compileRollups(s Schema) rollupPlan {
	plan := rollupPlan{spec: s.Blueprint}
	if !slices.ContainsFunc(s.Blueprint.Properties, blueprint.Property.Refreshed) {
		return plan
	}
	c := s.compiler(false)
	var columns, with, joins string
	for _, prop := range s.Blueprint.Properties {
		if prop.Rollup == nil {
			continue
		}
		value, err := c.rollup(s, prop)
		if err != nil {
			plan.broken = append(plan.broken, fmt.Errorf("%s: %w", prop.ID, err))
			continue
		}
		plan.props = append(plan.props, prop)
		plan.values = append(plan.values, value)
		if value.grouped == "" {
			columns += ", " + value.sql
			continue
		}
		name := "g" + strconv.Itoa(len(plan.props))
		with += ",\n" + name + " AS (" + value.grouped + ")"
		joins += "\n\tLEFT JOIN " + name + " ON " + name + ".key = parent.identifier"
		if value.empty != "" {
			columns += ", coalesce(" + name + ".v, " + value.empty + ")"
		} else {
			columns += ", " + name + ".v"
		}
	}
	columns += plan.computeColumns(s, c)
	after, limit := c.arg(""), c.arg(0)
	plan.after, plan.limit = len(c.args)-2, len(c.args)-1
	// Grouped rollups keep what relates to the batch's entities, and the
	// others read its rows' fields for $entity.
	plan.read = `WITH ` + rollupBatch + ` AS (
	SELECT * FROM entities parent
	WHERE parent.blueprint_id = ` + BlueprintID(s.Blueprint) + ` AND parent.identifier > ` + after + `
	ORDER BY parent.identifier
	LIMIT ` + limit + `
)` + with + `
SELECT parent.id, parent.identifier` + columns + `
	FROM ` + rollupBatch + ` parent` + joins + `
	ORDER BY parent.identifier`
	plan.args = c.args

	return plan
}

// computeColumns is SQL for what the computes reading rollups or lookups
// read beside the rollups, the entity's own data and each lookup they
// name, which it adds to the plan.
func (plan *rollupPlan) computeColumns(s Schema, c *compiler) string {
	var named []string
	for _, prop := range s.Blueprint.Properties {
		if prop.Compute != "" && prop.Refreshed() {
			plan.computes = true
			named = append(named, s.Blueprint.RefreshedInputs(prop)...)
		}
	}
	if !plan.computes {
		return ""
	}
	plan.order = s.Blueprint.RefreshOrder()
	columns := ", " + parentAlias + ".title, " + parentAlias + ".properties, " + parentAlias + ".relations, " + parentAlias + ".computed"
	for _, id := range slices.Compact(slices.Sorted(slices.Values(named))) {
		if prop, _ := s.Blueprint.Property(id); prop.Lookup == "" {
			continue
		}
		fld, err := c.reader().read(s.Blueprint, parentAlias, id, 0)
		if err != nil {
			plan.broken = append(plan.broken, fmt.Errorf("%s: %w", id, err))
			continue
		}
		plan.lookups = append(plan.lookups, id)
		columns += ", " + fld.json()
	}

	return columns
}

// refreshBatch works out the rollups of up to limit entities after an
// identifier, in identifier order, and writes those whose values changed.
// It says how many it read and wrote and the last identifier.
func (s Store) refreshBatch(ctx context.Context, plan rollupPlan, after string, limit int) (read, written int, last string, err error) {
	args := slices.Clone(plan.args)
	args[plan.after], args[plan.limit] = after, limit
	rows, err := s.db.QueryContext(ctx, plan.read, args...)
	if err != nil {
		return 0, 0, "", err
	}
	defer rows.Close()
	var ids, derived []string
	for rows.Next() {
		var (
			id                              string
			own                             blueprint.Entity
			properties, relations, computed []byte
		)
		raws := make([][]byte, len(plan.props))
		looked := make([][]byte, len(plan.lookups))
		targets := []any{&id, &last}
		for i := range raws {
			targets = append(targets, &raws[i])
		}
		if plan.computes {
			targets = append(targets, &own.Title, &properties, &relations, &computed)
			for i := range looked {
				targets = append(targets, &looked[i])
			}
		}
		if err := rows.Scan(targets...); err != nil {
			return 0, 0, "", err
		}
		values := map[string]any{}
		for i, prop := range plan.props {
			value, err := plan.values[i].store(raws[i])
			if err != nil {
				return 0, 0, "", fmt.Errorf("%s of %s: %w", prop.ID, last, err)
			}
			if value != nil {
				values[prop.ID] = value
			}
		}
		if plan.computes {
			own.Identifier = last
			if err := plan.compute(ctx, own, properties, relations, computed, looked, values); err != nil {
				return 0, 0, "", fmt.Errorf("computes of %s: %w", last, err)
			}
		}
		encoded, err := json.Marshal(values)
		if err != nil {
			return 0, 0, "", err
		}
		ids, derived = append(ids, id), append(derived, string(encoded))
		read++
	}
	if err := rows.Err(); err != nil {
		return 0, 0, "", err
	}
	rows.Close()
	if read == 0 {
		return 0, 0, after, nil
	}
	written, err = s.writeDerived(ctx, ids, derived)

	return read, written, last, err
}

// compute adds the computes reading rollups or lookups to values, an
// entity's rollups, working them out from those, its own data as stored
// and the lookups' values. A compute that fails stores nothing, as when
// the entity is written.
func (plan rollupPlan) compute(ctx context.Context, own blueprint.Entity, properties, relations, computed []byte, looked [][]byte, values map[string]any) error {
	known := map[string]any{}
	for _, column := range []struct {
		raw  []byte
		into any
	}{{properties, &own.Properties}, {relations, &own.Relations}, {computed, &known}} {
		if err := json.Unmarshal(column.raw, column.into); err != nil {
			return err
		}
	}
	lookups := map[string]any{}
	for i, id := range plan.lookups {
		var value any
		if looked[i] == nil {
			continue
		}
		if err := json.Unmarshal(looked[i], &value); err != nil {
			return fmt.Errorf("%s: %w", id, err)
		}
		lookups[id] = value
	}
	maps.Copy(known, values)
	worked, _ := plan.spec.ComputeRefreshed(ctx, own, known, lookups, plan.order)
	maps.Copy(values, worked)

	return nil
}

// writeDerived stores each entity's refreshed values where they changed.
// It locks the rows in identifier order first, the order connections'
// writes lock them in, so the two can't deadlock on each other. When they
// were updated stays: the entity's own data didn't change.
func (s Store) writeDerived(ctx context.Context, ids, derived []string) (int, error) {
	var written int
	err := s.db.QueryRowContext(ctx, `
		WITH v AS (
			SELECT * FROM unnest($1::uuid[], $2::jsonb[]) AS v (id, derived)
		), locked AS (
			SELECT e.id FROM entities e JOIN v ON v.id = e.id
			WHERE e.derived IS DISTINCT FROM v.derived
			ORDER BY e.blueprint_id, e.identifier COLLATE "C"
			FOR UPDATE OF e
		), written AS (
			UPDATE entities e SET derived = v.derived
			FROM v JOIN locked l ON l.id = v.id
			WHERE e.id = v.id AND e.derived IS DISTINCT FROM v.derived
			RETURNING 1
		)
		SELECT count(*) FROM written`, pq.Array(ids), pq.Array(derived)).Scan(&written)

	return written, err
}

// RefreshBatchSize is how many entities a refresh works out and writes at
// a time; tests lower it.
var RefreshBatchSize = 1000

// refreshAll refreshes the rollups of every entity of s's blueprint, a
// batch at a time, and says how many it read and wrote.
func (s Store) refreshAll(ctx context.Context, schema Schema) (read, written int, err error) {
	plan := compileRollups(schema)
	if plan.read == "" {
		return 0, 0, nil
	}
	for _, broken := range plan.broken {
		telemetry.Warn(ctx, "rollup or lookup not worked out, so it reads empty", broken, telemetry.Blueprint.String(schema.Blueprint.Identifier))
	}
	for after := ""; ; {
		n, w, last, err := s.refreshBatch(ctx, plan, after, RefreshBatchSize)
		if isDeadlock(err) {
			n, w, last, err = s.refreshBatch(ctx, plan, after, RefreshBatchSize)
		}
		read, written = read+n, written+w
		if err != nil || n < RefreshBatchSize {
			return read, written, err
		}
		after = last
	}
}

// Ref is what a statement reads: a field of a blueprint's entities, the
// entities themselves when Property is empty, or a scorecard's results.
type Ref struct {
	Blueprint, Property string
	Scorecard           string
}

// refs collects Refs; a nil one collects nothing.
type refs map[Ref]bool

func (r refs) add(ref Ref) {
	if r != nil {
		r[ref] = true
	}
}

// RollupReads lists what a rollup on s's blueprint reads: the entities it
// queries, the fields its query, op and by read, through relations and
// lookups, the fields of the entity it's for, and the scorecards whose
// results any of them read.
func RollupReads(s Schema, prop blueprint.Property) []Ref {
	c := s.compiler(false)
	c.reads = refs{{Blueprint: prop.Rollup.Query.Blueprint}: true}
	// What it read up to an error is all it reads until it compiles.
	_, _ = c.rollup(s, prop)

	return sortedRefs(c.reads)
}

// RefreshedReads lists what a refreshed property on s's blueprint reads
// from outside the refresh working it out: for a rollup, what RollupReads
// lists; for a compute reading rollups or lookups, the blueprint's
// entities, and what the lookups it names read, through relations to other
// entities. The rollups it names are worked out ahead of it in the same
// refresh, so they're left out.
func RefreshedReads(s Schema, prop blueprint.Property) []Ref {
	if prop.Rollup != nil {
		return RollupReads(s, prop)
	}
	c := s.compiler(false)
	c.reads = refs{{Blueprint: s.Blueprint.Identifier}: true}
	for _, id := range s.Blueprint.RefreshedInputs(prop) {
		if lookup, _ := s.Blueprint.Property(id); lookup.Lookup != "" {
			// What it read up to an error is all it reads until it compiles.
			_, _ = c.field(id)
		}
	}

	return sortedRefs(c.reads)
}

// conditionReads lists what a scorecard's conditions read, as RollupReads
// does: the entities it grades, and the fields its filters read.
func conditionReads(s Schema, conditions []Filter) []Ref {
	c := s.compiler(false)
	c.reads = refs{{Blueprint: s.Blueprint.Identifier}: true}
	for _, f := range conditions {
		_, _ = c.compile(f, 1)
	}

	return sortedRefs(c.reads)
}

func sortedRefs(r refs) []Ref {
	out := slices.Collect(maps.Keys(r))
	slices.SortFunc(out, func(a, b Ref) int {
		return strings.Compare(a.Scorecard+"\x00"+a.Blueprint+"\x00"+a.Property, b.Scorecard+"\x00"+b.Blueprint+"\x00"+b.Property)
	})

	return out
}
