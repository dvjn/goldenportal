package entity

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/lib/pq"

	"github.com/dvjn/goldenportal/internal/blueprint"
	"github.com/dvjn/goldenportal/internal/filter"
	"github.com/dvjn/goldenportal/internal/keyset"
)

// Filter is the catalog's filter language; see filter.Filter.
type Filter = filter.Filter

const (
	OpEq       = filter.OpEq
	OpNe       = filter.OpNe
	OpIn       = filter.OpIn
	OpContains = filter.OpContains
	OpExists   = filter.OpExists
	OpGt       = filter.OpGt
	OpGte      = filter.OpGte
	OpLt       = filter.OpLt
	OpLte      = filter.OpLte
	OpWithin   = filter.OpWithin
)

// MaxFilterDepth, MaxFilterConditions and MaxFilterHops keep filters cheap
// to compile and run.
const (
	MaxFilterDepth      = 5
	MaxFilterConditions = 50
	MaxFilterHops       = 3
)

// ParseFilter reads a filter from JSON. An empty string is no filter.
func ParseFilter(raw string) (*Filter, error) { return filter.Parse(raw) }

// CheckFilter reports whether a filter fits a blueprint, without running
// it, as publishing and the filters people write are checked: the
// scorecards, tiers and checks it names must be s's.
func CheckFilter(s Schema, f Filter) error {
	_, err := s.compiler(true).compile(f, 1)
	return err
}

// Where compiles a filter for a query of s's entities as e. Its values
// number after args, and come back added to them.
func Where(s Schema, f Filter, args []any) (string, []any, error) {
	c := s.compiler(false)
	c.args = args
	sql, err := c.compile(f, 1)

	return sql, c.args, err
}

// compiler turns a filter into SQL, adding values as query arguments.
// specs are the blueprints relations lead to, and hops how many it has
// followed to reach spec. Strict, a scorecard, tier or check the ladders
// don't have is an error. Stored filters, sorts and paths were checked
// when published, so run after a scorecard changes, they match nothing
// and read empty instead.
type compiler struct {
	spec       blueprint.Spec
	specs      map[string]blueprint.Spec
	ladders    map[string]blueprint.Ladder
	strict     bool
	args       []any
	conditions int
	hops       int
	// joins are the scorecards whose results the statement joins, in the
	// order joinedRow numbers them.
	joins []string
	// outer is the entity a rollup is for, whose fields Outer values read,
	// or nil outside a rollup.
	outer *outerScope
	// reads, if set, collects what the statement reads.
	reads refs
}

// outerScope is the entity a rollup's query is for: one of spec's, aliased
// as alias in the statement around the query.
type outerScope struct {
	spec  blueprint.Spec
	alias string
}

func (c *compiler) field(path string) (field, error) {
	return c.reader().read(c.spec, "e", path, c.hops)
}

func (c *compiler) reader() reader {
	return reader{specs: c.specs, ladders: c.ladders, strict: c.strict, reads: c.reads}
}

// joined reads a result field of e from its scorecard's result joined
// once to the statement, for sorts, groups and aggregates, which read it
// on every row.
func (c *compiler) joined(fld field) field {
	if fld.result == nil || fld.result.of != "e" {
		return fld
	}
	at := slices.Index(c.joins, fld.result.scorecard)
	if at < 0 {
		at = len(c.joins)
		c.joins = append(c.joins, fld.result.scorecard)
	}
	row := joinedRow(at)
	fld.value = fld.result.read(row)
	if fld.rank != "" {
		fld.rank = tierRank(row)
	}

	return fld
}

// from is the statement's FROM: the entities as e, and the results it
// joins. An entity has at most one result per scorecard.
func (c *compiler) from() string {
	from := " FROM entities e"
	for i, scorecard := range c.joins {
		row := joinedRow(i)
		from += "\n\tLEFT JOIN scorecard_results " + row + " ON " + row + ".scorecard_id = " + scorecardID(scorecard) +
			" AND " + row + ".entity_id = e.id"
	}

	return from
}

// fork is a copy of c that adds arguments of its own.
func (c *compiler) fork() *compiler {
	fork := *c
	fork.args, fork.joins = slices.Clone(c.args), slices.Clone(c.joins)

	return &fork
}

func (c *compiler) arg(value any) string {
	c.args = append(c.args, value)
	return "$" + strconv.Itoa(len(c.args))
}

func (c *compiler) compile(f Filter, depth int) (string, error) {
	if depth > MaxFilterDepth {
		return "", fmt.Errorf("filters can nest at most %d levels", MaxFilterDepth)
	}
	c.conditions++
	if c.conditions > MaxFilterConditions {
		return "", fmt.Errorf("filters can have at most %d conditions", MaxFilterConditions)
	}

	switch {
	case len(f.And) > 0 || len(f.Or) > 0:
		joiner, parts := " AND ", f.And
		if len(f.Or) > 0 {
			joiner, parts = " OR ", f.Or
		}
		sqls := make([]string, 0, len(parts))
		for _, part := range parts {
			sql, err := c.compile(part, depth+1)
			if err != nil {
				return "", err
			}
			sqls = append(sqls, sql)
		}
		return "(" + strings.Join(sqls, joiner) + ")", nil
	case f.Not != nil:
		sql, err := c.compile(*f.Not, depth+1)
		if err != nil {
			return "", err
		}
		return "NOT coalesce(" + sql + ", false)", nil
	}

	return c.condition(f)
}

func (c *compiler) condition(f Filter) (string, error) {
	if name, rest, ok := strings.Cut(f.Property, "."); ok {
		if prop, ok := c.spec.Property(name); ok && (prop.IsRelation() || prop.Lookup != "") {
			return c.follow(f, name, rest)
		}
	}
	if prop, ok := c.spec.Property(f.Property); ok && prop.Lookup != "" {
		f.Property = prop.Lookup
		return c.condition(f)
	}
	fld, err := c.field(f.Property)
	if err != nil {
		return "", err
	}
	if f.ValuesFrom != "" {
		return "", fmt.Errorf("values on %s names %s, which isn't set here", f.Property, f.ValuesFrom)
	}
	if err := c.checkOuter(f); err != nil {
		return "", err
	}
	if err := c.checkScorecard(fld, f); err != nil {
		return "", err
	}
	if fld.result != nil {
		if _, ok := f.Value.(Outer); ok {
			return "", fmt.Errorf("%s is read from a scorecard's result, which a rollup can't compare with $entity", f.Property)
		}
		return c.resultCondition(fld, f)
	}

	return c.match(fld, f)
}

// match is SQL for whether fld meets f's comparison.
func (c *compiler) match(fld field, f Filter) (string, error) {
	switch f.Op {
	case OpExists:
		if fld.kind == kindTier {
			return "(coalesce(" + fld.value + ", '') <> '')", nil
		}
		if fld.nullable && fld.column {
			return "(" + fld.value + " IS NOT NULL)", nil
		}
		if fld.column {
			return "true", nil
		}
		return "(" + fld.value + " IS NOT NULL AND " + fld.value + " <> 'null'::jsonb)", nil
	case OpEq, OpNe:
		sql, err := c.equals(fld, f.Property, f.Value)
		if err != nil {
			return "", err
		}
		if f.Op == OpNe {
			return "NOT coalesce(" + sql + ", false)", nil
		}
		return sql, nil
	case OpIn:
		if err := checkIn(f); err != nil {
			return "", err
		}
		// A list written empty, as a filter bound to no values is, matches nothing.
		if len(f.Values) == 0 {
			return "false", nil
		}
		sqls := make([]string, 0, len(f.Values))
		for _, value := range f.Values {
			sql, err := c.equals(fld, f.Property, value)
			if err != nil {
				return "", err
			}
			sqls = append(sqls, sql)
		}
		return "(" + strings.Join(sqls, " OR ") + ")", nil
	case OpContains:
		text, ok := f.Value.(string)
		if !ok {
			return "", fmt.Errorf("contains on %s needs a text value", f.Property)
		}
		if fld.many {
			return c.equals(fld, f.Property, text)
		}
		return "(" + textOf(fld) + " ILIKE " + c.arg("%"+likeEscaper.Replace(text)+"%") + ")", nil
	case OpGt, OpGte, OpLt, OpLte:
		return c.compare(fld, f)
	case OpWithin:
		return c.within(fld, f)
	}

	return "", fmt.Errorf("unknown op %q on %s; use eq, ne, in, contains, exists, gt, gte, lt, lte or within", f.Op, f.Property)
}

// checkIn reports an in without a list of values.
func checkIn(f Filter) error {
	if f.Value != nil {
		return fmt.Errorf("in on %s takes values, a list or a variable such as $input.team, not value", f.Property)
	}
	if f.Values == nil {
		return fmt.Errorf("in on %s needs values", f.Property)
	}

	return nil
}

// resultCondition matches entities by their result on a scorecard with a
// semi-join on scorecard_results: (scorecard_id, tier, entity_id) answers
// tiers, and the GIN on criteria checks' statuses and failing checks. Ne
// is the eq it negates, so it also matches entities not evaluated.
func (c *compiler) resultCondition(fld field, f Filter) (string, error) {
	res := *fld.result
	if f.Op == OpNe {
		f.Op = OpEq
		sql, err := c.resultCondition(fld, f)
		if err != nil {
			return "", err
		}
		return "NOT " + sql, nil
	}
	var values []any
	switch f.Op {
	case OpEq:
		if f.Value == nil {
			return "", fmt.Errorf("compare %s with a value, or use exists", f.Property)
		}
		values = []any{f.Value}
	case OpIn:
		if err := checkIn(f); err != nil {
			return "", err
		}
		values = f.Values
	}
	listed := f.Op == OpEq || f.Op == OpIn
	switch {
	case fld.kind == kindTier && (listed || f.Op == OpExists):
		return c.tierCondition(res, f, values)
	case fld.check != "" && f.Op == OpExists:
		return c.statusOf(res, []string{fld.check}, CheckStatuses), nil
	case fld.check != "" && listed:
		statuses := map[string]any{}
		for _, value := range values {
			status, ok := value.(string)
			if !ok {
				return "", fmt.Errorf("%s is a check's status: %s", f.Property, strings.Join(CheckStatuses, ", "))
			}
			statuses[status] = nil
		}
		return c.statusOf(res, []string{fld.check}, slices.Sorted(maps.Keys(statuses))), nil
	case fld.many && (listed || f.Op == OpContains):
		if f.Op == OpContains {
			values = []any{f.Value}
		}
		failing := make([]string, len(values))
		for i, value := range values {
			check, ok := value.(string)
			if !ok {
				return "", fmt.Errorf("%s lists checks by identifier, so compare it with text", f.Property)
			}
			failing[i] = check
		}
		return c.statusOf(res, failing, []string{"failed"}), nil
	}
	inner := fld
	inner.value, inner.result, inner.nullable = res.read(resultRow), nil, true
	sql, err := c.match(inner, f)
	if err != nil {
		return "", err
	}

	return res.matching(sql), nil
}

// tierCondition matches tiers by name, "" for evaluated with no tier.
// Entities not evaluated have no tier to match, so only not and ne reach
// them.
func (c *compiler) tierCondition(res result, f Filter, values []any) (string, error) {
	if f.Op == OpExists {
		return res.matching(resultRow + ".tier <> ''"), nil
	}
	tiers := make([]string, 0, len(values))
	for _, value := range values {
		tier, ok := value.(string)
		if !ok {
			return "", fmt.Errorf("%s is text", f.Property)
		}
		tiers = append(tiers, tier)
	}
	if len(tiers) == 0 {
		return "false", nil
	}

	return res.matching(resultRow + ".tier = ANY(" + c.arg(pq.Array(tiers)) + "::text[])"), nil
}

// statusOf matches results where any of checks has any of statuses, as
// containments the GIN on criteria answers.
func (c *compiler) statusOf(res result, checks, statuses []string) string {
	var sqls []string
	for _, check := range checks {
		for _, status := range statuses {
			encoded, _ := json.Marshal(map[string]any{check: map[string]string{"status": status}})
			sqls = append(sqls, resultRow+".criteria @> "+c.arg(string(encoded))+"::jsonb")
		}
	}
	if len(sqls) == 0 {
		return "false"
	}

	return res.matching("(" + strings.Join(sqls, " OR ") + ")")
}

// checkScorecard reports, strictly, a tier the scorecard a field reads
// doesn't have, or a status no check has. A scorecard not in ladders isn't
// published, so it has no results to compare.
func (c *compiler) checkScorecard(fld field, f Filter) error {
	if !c.strict {
		return nil
	}
	var values []any
	switch f.Op {
	case OpEq, OpNe:
		values = []any{f.Value}
	case OpIn:
		values = f.Values
	}
	scorecard := fld.scorecard
	if fld.check != "" {
		scorecard = fld.checkOf
	}
	switch ladder, ok := c.ladders[scorecard]; {
	case !ok:
	case fld.kind == kindTier:
		names := ladder.Names()
		for _, value := range values {
			if name, _ := value.(string); !slices.Contains(names, name) {
				return fmt.Errorf("%s is a tier of %s: %s, or \"\" for evaluated with no tier, not %v",
					f.Property, fld.scorecard, strings.Join(names[1:], ", "), quoted(value))
			}
		}
	case fld.check != "":
		for _, value := range values {
			if status, _ := value.(string); !slices.Contains(CheckStatuses, status) {
				return fmt.Errorf("%s is a check's status: %s, not %v", f.Property, strings.Join(CheckStatuses, ", "), quoted(value))
			}
		}
	}

	return nil
}

// quoted writes a value as JSON would, so text reads apart from numbers.
func quoted(value any) string {
	encoded, _ := json.Marshal(value)
	return string(encoded)
}

// within matches dates in the last duration, from that long ago on.
func (c *compiler) within(fld field, f Filter) (string, error) {
	text, _ := f.Value.(string)
	duration, ok := filter.ParseDuration(text)
	if !ok {
		return "", fmt.Errorf("within on %s takes a duration, such as 30m, 12h, 7d or 2w", f.Property)
	}
	if fld.kind != kindDate {
		return "", fmt.Errorf("within on %s only compares dates", f.Property)
	}

	return "(" + fld.time() + " >= now() - " + c.arg(strconv.FormatInt(int64(duration/time.Second), 10)+" seconds") + "::interval)", nil
}

// follow matches entities whose relation name points at an entity matching
// the condition on rest, as service.owner does for a deployment. A lookup
// follows the relations it reads through. Many-relations match when any
// entity they point at does.
func (c *compiler) follow(f Filter, name, rest string) (string, error) {
	prop, _ := c.spec.Property(name)
	switch {
	case prop.Lookup != "":
		f.Property = prop.Lookup + "." + rest
		return c.condition(f)
	case c.hops >= MaxFilterHops:
		return "", fmt.Errorf("%s follows more than %d relations and scorecards", f.Property, MaxFilterHops)
	}
	target, ok := c.specs[prop.Relation]
	if !ok {
		return "", fmt.Errorf("%s follows %s to %s, which isn't published", f.Property, name, prop.Relation)
	}
	// The subquery's aliases shadow the outer ones, so the condition
	// compiles as it would on target's own entities.
	inner := &compiler{
		spec: target, specs: c.specs, ladders: c.ladders, strict: c.strict, args: c.args, conditions: c.conditions, hops: c.hops + 1,
		outer: c.outer, reads: c.reads,
	}
	c.reads.add(Ref{Blueprint: c.spec.Identifier, Property: name})
	f.Property = rest
	sql, err := inner.condition(f)
	c.args, c.conditions = inner.args, inner.conditions
	if err != nil {
		return "", err
	}

	// Postgres hashes the matching identifiers once, rather than comparing
	// each entity's relation with all of them.
	matching := "(SELECT e.identifier FROM entities e WHERE e.blueprint_id = " + BlueprintID(target) + " AND " + sql + ")"
	relation := "e.relations -> " + quoteLiteral(prop.ID)
	if !prop.Many {
		return "((e.relations ->> " + quoteLiteral(prop.ID) + ") IN " + matching + ")", nil
	}

	return "EXISTS (SELECT 1 FROM jsonb_array_elements_text(CASE WHEN jsonb_typeof(" + relation + ") = 'array' THEN " +
		relation + " END) target(identifier) WHERE target.identifier IN " + matching + ")", nil
}

// equals matches a value, or for lists and many-relations, one of their
// items. A tier of "" matches evaluated with no tier.
func (c *compiler) equals(fld field, property string, value any) (string, error) {
	if value == nil {
		return "", fmt.Errorf("compare %s with a value, or use exists", property)
	}
	if outer, ok := value.(Outer); ok {
		return c.equalsOuter(fld, outer)
	}
	if fld.connection != "" {
		text, ok := value.(string)
		if !ok {
			return "", fmt.Errorf("%s is text", property)
		}
		return "(" + fld.connection + " = (SELECT id FROM config_documents WHERE kind = 'connection' AND identifier = " + c.arg(text) + "))", nil
	}
	if fld.column && (fld.kind == "integer" || fld.kind == "number") {
		number, ok := value.(float64)
		if !ok {
			return "", fmt.Errorf("%s is a number", property)
		}
		return "((" + fld.value + ")::numeric = " + c.arg(number) + ")", nil
	}
	if fld.column {
		text, ok := value.(string)
		if !ok {
			return "", fmt.Errorf("%s is text", property)
		}
		switch fld.kind {
		case kindDate:
			return "(" + fld.value + " = " + c.arg(text) + "::timestamptz)", nil
		}
		return "(" + fld.value + " = " + c.arg(text) + ")", nil
	}
	if fld.many {
		value = []any{value}
	}
	// Containment on the whole column is what its GIN index answers.
	if fld.jsonb != "" {
		encoded, err := json.Marshal(map[string]any{fld.key: value})
		if err != nil {
			return "", err
		}
		return "(" + fld.jsonb + " @> " + c.arg(string(encoded)) + "::jsonb)", nil
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		return "", err
	}
	if fld.many {
		return "(" + fld.value + " @> " + c.arg(string(encoded)) + "::jsonb)", nil
	}

	return "(" + fld.value + " = " + c.arg(string(encoded)) + "::jsonb)", nil
}

func (c *compiler) compare(fld field, f Filter) (string, error) {
	operator := map[string]string{OpGt: ">", OpGte: ">=", OpLt: "<", OpLte: "<="}[f.Op]
	if outer, ok := f.Value.(Outer); ok {
		return c.compareOuter(fld, f, outer, operator)
	}
	switch {
	case fld.kind == "number" || fld.kind == "integer":
		number, ok := f.Value.(float64)
		if !ok {
			return "", fmt.Errorf("%s on %s needs a number", f.Op, f.Property)
		}
		return "(" + fld.number() + " " + operator + " " + c.arg(number) + ")", nil
	case fld.kind == kindDate:
		text, ok := f.Value.(string)
		if !ok {
			return "", fmt.Errorf("%s on %s needs a date", f.Op, f.Property)
		}
		return "(" + fld.time() + " " + operator + " " + c.arg(text) + "::timestamptz)", nil
	}

	return "", fmt.Errorf("%s only compares numbers and dates", f.Property)
}

// textOf is a field's value as text.
func textOf(fld field) string {
	if fld.column {
		return fld.value
	}

	return "(" + fld.value + " #>> '{}')"
}

// orderBy is SQL ordering by sortOrder's columns.
func (c *compiler) orderBy(sort string) (string, error) {
	order, _, err := c.sortOrder(sort)
	return order.SQL(), err
}

// sortOrder sorts by a path, ascending unless it starts with "-". Empty
// values sort lowest, first going up and last coming down, so one index
// serves both. Ties fall back to the title, then the identifier, so pages
// are stable. Tiers sort up their scorecard's ladder, lowest first, by the
// rank stored with each result; not evaluated sorts below no tier. Seekable
// says an index can hold the order, so a page can seek to its cursor.
func (c *compiler) sortOrder(sort string) (order keyset.Order, seekable bool, err error) {
	ties := keyset.Order{{SQL: "e.title", Type: keyset.Text}, {SQL: "e.identifier", Type: keyset.Text}}
	if sort == "" {
		return ties, true, nil
	}
	path, desc := strings.CutPrefix(sort, "-")
	fld, err := c.field(path)
	if err != nil {
		return nil, false, err
	}
	if fld.many || fld.kind == "object" {
		return nil, false, fmt.Errorf("%s holds a list or an object, which can't be sorted", path)
	}
	fld = c.joined(fld)
	key := keyset.Column{SQL: fld.sortKey(), Type: fld.sortType(), Desc: desc, Nullable: true}
	// The rank is the ladder's as last evaluated, until a publish's evaluation re-ranks.
	if fld.kind == kindTier {
		key.SQL = fld.rank
	}
	_, indexable := indexKey(c.spec, fld, key.SQL, UseSort)
	direct := !strings.Contains(key.SQL, "SELECT")
	seekable = direct && (indexable || fld.timestamp != "" || fld.builtIn == "title" || fld.builtIn == "identifier")

	return append(keyset.Order{key}, ties...), seekable, nil
}

// quoteLiteral quotes a property name for SQL. Names are validated as
// letters, digits and _, so this is belt and braces.
func quoteLiteral(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "''") + "'"
}
