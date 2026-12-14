package blueprint

import (
	"fmt"
	"regexp"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/dvjn/goldenportal/internal/configdoc"
	"github.com/dvjn/goldenportal/internal/filter"
	"github.com/dvjn/goldenportal/internal/widget"
)

// Rollup works a property's value out from related entities: those a
// query picks, where $entity is the entity the value is for, summed up as
// a stat's value sums them up, or with Latest, the value at a path of the
// one with the greatest By.
type Rollup struct {
	Query widget.Query `json:"query"`
	widget.Summary
	Latest string `json:"latest,omitempty"`
	By     string `json:"by,omitempty"`
}

// OpLatest is the op of a rollup taking the latest entity's value.
const OpLatest = "latest"

// Op is how the rollup sums up its entities, with the path it works on.
func (r Rollup) Op() (op, path string) {
	if r.Latest != "" {
		return OpLatest, r.Latest
	}

	return r.Summary.Op()
}

// Describe says what the rollup works out, such as max releasedAt of
// release or count of tag.
func (r Rollup) Describe() string {
	op, path := r.Op()
	if path != "" {
		op += " " + path
	}
	if r.By != "" {
		op += " by " + r.By
	}

	return op + " of " + r.Query.Blueprint
}

// Filters are the filters the rollup compares with: its query's and its
// share's, either of which may be nil.
func (r Rollup) Filters() []*filter.Filter { return []*filter.Filter{r.Query.Filter, r.Share} }

// RollupFields are the keys a rollup takes: a stat value's, and latest with by.
var RollupFields = slices.Concat(widget.ValueFields, []string{OpLatest, "by"})

// rollupTypes are the types the ops give; min, max and latest give the
// type of the value at their path.
var rollupTypes = map[string]string{
	widget.OpCount: "integer", widget.OpDistinct: "integer", widget.OpShare: "number",
	"sum": "number", "avg": "number", "p50": "number", "p90": "number", "p95": "number", "p99": "number",
}

// RollupType is the type a rollup's op gives, or "" when it's the type of
// the value at its path.
func RollupType(op string) string { return rollupTypes[op] }

// rollup reads a property rolled up from related entities. Its type
// follows from its op, or for min, max and latest from the value at their
// path, which Check compares a declared type with.
func (p *parser) rollup(prop Property, path string, key *yaml.Node, fields map[string]*yaml.Node) Property {
	prop = p.readRollup(prop, path, fields)
	prop.Type, prop.Format = p.rollupType(prop, path, key, fields)

	return prop
}

func (p *parser) readRollup(prop Property, path string, fields map[string]*yaml.Node) Property {
	node, at := fields["rollup"], path+".rollup"
	r := &Rollup{}
	prop.Rollup = r
	rollupFields, ok := p.Fields(node, at, RollupFields...)
	if !ok {
		return prop
	}
	// $input and $entity are checked as on an entity page, where $entity
	// is the entity the value is for.
	scope := widget.Scope{Blueprint: p.blueprint, Entity: true}
	switch query := rollupFields["query"]; {
	case query == nil:
		p.Errorf(node, at+".query", "add the query whose entities it rolls up, such as {blueprint: release, filter: {property: project, op: eq, value: $entity}}")
	case query.Kind == yaml.MappingNode && configdoc.Field(query, "blueprint") == nil:
		p.Errorf(query, at+".query.blueprint", "add the blueprint whose entities it rolls up")
	default:
		r.Query = widget.ReadQuery(&p.Reader, node, query, at+".query", scope)
	}
	if n := rollupFields["jq"]; n != nil {
		p.Errorf(n, at+".jq", "a rollup can't run jq over entities, since that loads them; sum them up with count, share, sum, avg, min, max, "+
			"p50, p90, p95, p99 or distinct, or take the latest one's value with latest and by")
	}
	if n := rollupFields["unit"]; n != nil {
		p.Errorf(n, at+".unit", "a rollup stores the value alone, so it takes no unit; show one with display.unit")
	}
	if !widget.OneOp(&p.Reader, rollupFields, at, "a rollup", slices.Concat(widget.SummaryOps, []string{OpLatest})) {
		return prop
	}
	r.Summary = widget.ParseSummary(&p.Reader, rollupFields, at, scope)
	r.Unit = ""
	if n := rollupFields[OpLatest]; n != nil {
		r.Latest = p.Text(n, at+".latest")
		if !widget.ValidPath(r.Latest) {
			p.Errorf(n, at+".latest", "latest takes the path of the value to take, such as shipsArtifact")
		}
		if rollupFields["by"] == nil {
			p.Errorf(n, at+".by", "latest needs by, the path of the date or number that says which entity is the latest, such as releasedAt")
		}
	}
	if n := rollupFields["by"]; n != nil {
		r.By = p.Text(n, at+".by")
		switch {
		case r.Latest == "":
			p.Errorf(n, at+".by", "by says which entity is the latest, so it goes with latest")
		case !widget.ValidPath(r.By):
			p.Errorf(n, at+".by", "by takes the path of a date or number, such as releasedAt")
		}
	}
	for _, f := range r.Filters() {
		switch {
		case widget.Uses(f, widget.ValueMe):
			p.Errorf(node, at, "a rollup is stored once for everyone, so it can't compare with %s", widget.ValueMe)
		case widget.Uses(f, widget.ValueToday):
			p.Errorf(node, at, "a rollup can't compare with %s; keep recent entities with within, such as {property: finishedAt, op: within, value: 30d}", widget.ValueToday)
		}
	}

	return prop
}

// rollupType reads a rollup's type and format: those its op gives, or
// those written, which must match it.
func (p *parser) rollupType(prop Property, path string, key *yaml.Node, fields map[string]*yaml.Node) (valueType, format string) {
	op, _ := prop.Rollup.Op()
	inferred := RollupType(op)
	n := fields["type"]
	if n == nil {
		if f := fields["format"]; f != nil && inferred == "" {
			p.Errorf(f, path+".format", "write the type with the format, such as type: string with format: date-time")
			return "", ""
		}
		return inferred, p.format(fields["format"], path+".format", inferred)
	}
	valueType = p.Text(n, path+".type")
	switch {
	case !slices.Contains(propertyTypes, valueType):
		p.Errorf(configdoc.OrNode(n, key), path+".type", "type must be one of %s", strings.Join(propertyTypes, ", "))
		return "", ""
	case inferred != "" && valueType != inferred:
		p.Errorf(n, path+".type", "%s gives %s, so leave type out or write type: %s", op, article(inferred), inferred)
		return inferred, ""
	}

	return valueType, p.format(fields["format"], path+".format", valueType)
}

// checkRollups checks what each rollup's filters read of the entity it's
// for: properties it has, whose values connections write or the portal
// works out as it writes them.
func (p *parser) checkRollups(spec Spec) {
	for _, prop := range spec.Properties {
		if prop.Rollup == nil {
			continue
		}
		var refs []string
		for _, f := range prop.Rollup.Filters() {
			refs = append(refs, widget.FilterEntityRefs(f)...)
		}
		for _, name := range slices.Compact(slices.Sorted(slices.Values(refs))) {
			target, ok := spec.Property(name)
			var message string
			switch {
			case slices.Contains(BuiltIns, name):
			case !ok:
				message = fmt.Sprintf("unknown variable $entity.%s; %s has no property %q", name, spec.Identifier, name)
			case target.Refreshed():
				message = fmt.Sprintf("$entity.%s is a rollup too, which a rollup can't compare with", name)
			}
			if message != "" {
				p.Issues = append(p.Issues, Issue{Severity: SeverityError, Path: "spec.properties." + prop.ID + ".rollup", Line: prop.line, Message: message})
			}
		}
	}
}

// checkComputesOfRollups warns of a computed property naming a rollup:
// computed properties are worked out as entities are written, before
// their rollups are, so it reads empty. A name counts as a whole token,
// as in .latestReleaseAt but not .latestReleaseAtUTC.
func (p *parser) checkComputesOfRollups(spec Spec) {
	for _, prop := range spec.Properties {
		if prop.Compute == "" {
			continue
		}
		for _, rollup := range spec.Properties {
			if rollup.Refreshed() && namesToken(prop.Compute, rollup.ID) {
				p.Issues = append(p.Issues, Issue{
					Severity: SeverityWarning, Path: "spec.properties." + prop.ID + ".compute", Line: prop.line,
					Message: fmt.Sprintf("reads rollup %s, which computed properties can't see yet: it reads empty", rollup.ID),
				})
			}
		}
	}
}

// namesToken reports whether name appears in expression as a whole
// token, not as part of a longer name or a $variable.
func namesToken(expression, name string) bool {
	return regexp.MustCompile(`(^|[^A-Za-z0-9_$])` + regexp.QuoteMeta(name) + `([^A-Za-z0-9_]|$)`).MatchString(expression)
}
