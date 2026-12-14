package blueprint

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/dvjn/goldenportal/internal/configdoc"
	"github.com/dvjn/goldenportal/internal/filter"
	"github.com/dvjn/goldenportal/internal/widget"
)

// Check finds problems that depend on other blueprints: relation targets and
// lookup paths. published holds the published blueprints by identifier.
// Unknown targets are warnings, so blueprints that relate to each other can
// be published in either order.
func Check(spec Spec, published map[string]Spec) []Issue {
	find := func(identifier string) (Spec, bool) {
		if identifier == spec.Identifier {
			return spec, true
		}
		other, ok := published[identifier]
		return other, ok
	}

	var issues []Issue
	for _, rel := range spec.Properties {
		if !rel.IsRelation() {
			continue
		}
		if _, ok := find(rel.Relation); !ok && ValidIdentifier(rel.Relation) {
			issues = append(issues, Issue{
				Severity: SeverityWarning, Path: "spec.properties." + rel.ID + ".relation", Line: rel.line,
				Message: fmt.Sprintf("no blueprint %q is published yet, so these relations won't resolve until it is", rel.Relation),
			})
		}
	}

	for _, lookup := range spec.Properties {
		if lookup.Lookup == "" {
			continue
		}
		segments := strings.Split(lookup.Lookup, ".")
		if len(segments) < 2 || len(segments) > MaxLookupHops+1 {
			continue
		}
		issue := func(severity, format string, args ...any) {
			issues = append(issues, Issue{
				Severity: severity, Path: "spec.properties." + lookup.ID + ".lookup",
				Line: lookup.line, Message: fmt.Sprintf(format, args...),
			})
		}

		current := spec
		for i, segment := range segments {
			if i == len(segments)-1 {
				if !slices.Contains(BuiltIns, segment) && !current.hasValue(segment) {
					issue(SeverityError, "%s has no property %q to look up", current.Identifier, segment)
				}
				break
			}
			rel, ok := current.relation(segment)
			if !ok {
				issue(SeverityError, "%s has no relation %q", current.Identifier, segment)
				break
			}
			if rel.Many {
				issue(SeverityError, "%s.%s relates to many entities, so it can't be looked up through", current.Identifier, segment)
				break
			}
			next, ok := find(rel.Relation)
			if !ok {
				issue(SeverityWarning, "this can't be checked until %q is published", rel.Relation)
				break
			}
			current = next
		}
	}

	return issues
}

func (s Spec) relation(id string) (Property, bool) {
	prop, ok := s.property(id)

	return prop, ok && prop.IsRelation()
}

func (s Spec) property(id string) (Property, bool) {
	for _, prop := range s.Properties {
		if prop.ID == id {
			return prop, true
		}
	}

	return Property{}, false
}

// hasValue reports whether id is a stored or computed property, the
// values a lookup can end on. Lookups of lookups aren't followed, and a
// scorecard's result is read by path, as a column or filter.
func (s Spec) hasValue(id string) bool {
	prop, ok := s.property(id)

	return ok && prop.Lookup == "" && !prop.IsRelation() && !prop.IsScorecard()
}

// RollsUp reports whether any rollup of s reads identifier's entities.
func (s Spec) RollsUp(identifier string) bool {
	return slices.ContainsFunc(s.Properties, func(prop Property) bool {
		return prop.Rollup != nil && prop.Rollup.Query.Blueprint == identifier
	})
}

// RelatesTo reports whether any relation of s targets identifier.
func (s Spec) RelatesTo(identifier string) bool {
	return slices.ContainsFunc(s.Properties, func(prop Property) bool { return prop.Relation == identifier })
}

// HasProperty reports whether id is a stored property or relation, which connections write.
func (s Spec) HasProperty(id string) bool {
	prop, ok := s.property(id)
	return ok && !prop.Derived()
}

// Property returns the property named id.
func (s Spec) Property(id string) (Property, bool) { return s.property(id) }

// ScorecardProperty returns the property naming scorecard, the
// blueprint's own name for its results, if it has one.
func (s Spec) ScorecardProperty(scorecard string) (Property, bool) {
	i := slices.IndexFunc(s.Properties, func(p Property) bool { return p.Scorecard == scorecard })
	if i < 0 {
		return Property{}, false
	}

	return s.Properties[i], true
}

// Ladder is what blueprints need of a published scorecard, which this
// package can't import: its title, the blueprint it scores and its tiers,
// lowest first, with their checks.
type Ladder struct {
	Title     string `json:"title"`
	Blueprint string `json:"blueprint"`
	Tiers     []Rung `json:"tiers"`
	// Deleted marks a scorecard a pending change deletes, which nothing
	// may read.
	Deleted bool `json:"-"`
	// Conditions are what its results follow from: the filters its scope,
	// checks and whens compare with, which a rollup of its tiers reads
	// through.
	Conditions []filter.Filter `json:"-"`
}

// Rung is one tier of a ladder.
type Rung struct {
	Name  string `json:"name"`
	Title string `json:"title"`
	Color string `json:"color,omitempty"`
	// Criteria are keyed by check identifier; only the keys are read.
	Criteria map[string]any `json:"-"`
}

// Names lists the tier names lowest first, after "" for no tier, which is
// the order tiers sort in.
func (l Ladder) Names() []string {
	names := []string{""}
	for _, rung := range l.Tiers {
		names = append(names, rung.Name)
	}

	return names
}

// Checks lists the identifiers of the ladder's checks, sorted.
func (l Ladder) Checks() []string {
	var checks []string
	for _, rung := range l.Tiers {
		for id := range rung.Criteria {
			checks = append(checks, id)
		}
	}
	slices.Sort(checks)

	return checks
}

// Ladders reads every published scorecard's ladder, by identifier, with any
// that ctx has pending in their place. Sources that don't read are left out.
func Ladders(ctx context.Context, db configdoc.DB) (map[string]Ladder, error) {
	sources, err := configdoc.NewStore(db, "scorecard").PublishedSources(ctx)
	if err != nil {
		return nil, err
	}
	for name, source := range configdoc.PendingSources(ctx, "Scorecard") {
		sources[name] = source
	}
	ladders := map[string]Ladder{}
	for identifier, source := range sources {
		if source == configdoc.DeletedSource {
			ladders[identifier] = Ladder{Deleted: true}
			continue
		}
		r := &configdoc.Reader{}
		doc := configdoc.ReadDocument(r, source, "Scorecard")
		target, tiers := configdoc.Field(doc.Spec, "blueprint"), configdoc.Field(doc.Spec, "tiers")
		if configdoc.HasErrors(r.Issues) || target == nil || tiers == nil {
			continue
		}
		ladder := Ladder{Title: doc.Meta.Title, Blueprint: target.Value}
		if tiers.Decode(&ladder.Tiers) != nil {
			continue
		}
		for i, rung := range ladder.Tiers {
			if rung.Title == "" {
				ladder.Tiers[i].Title = rung.Name
			}
		}
		ladder.Conditions = conditions(doc.Spec, tiers)
		ladders[identifier] = ladder
	}

	return ladders, nil
}

// conditions reads the filters a scorecard's scope, checks and whens
// compare with, leaving out any that don't read, and the checks waiting
// for data, which aren't run. Their whens run, to skip them.
func conditions(spec, tiers *yaml.Node) []filter.Filter {
	nodes := []*yaml.Node{configdoc.Field(spec, "filter")}
	for _, tier := range tiers.Content {
		criteria := configdoc.Field(tier, "criteria")
		if criteria == nil {
			continue
		}
		for i := 1; i < len(criteria.Content); i += 2 {
			criterion := criteria.Content[i]
			if !(&configdoc.Reader{}).Bool(configdoc.Field(criterion, "pending"), "pending") {
				nodes = append(nodes, configdoc.Field(criterion, "check"))
			}
			nodes = append(nodes, configdoc.Field(criterion, "when"))
		}
	}
	var out []filter.Filter
	for _, node := range nodes {
		if node == nil {
			continue
		}
		if f := widget.ReadFilter(&configdoc.Reader{}, node, ""); f != nil {
			out = append(out, *f)
		}
	}

	return out
}

// CheckScorecards checks each scorecard property names a published
// scorecard of this blueprint. One not yet published is a warning, so a
// blueprint and its scorecard can be published in either order.
func CheckScorecards(spec Spec, ladders map[string]Ladder) []Issue {
	var issues []Issue
	for _, prop := range spec.Properties {
		if !prop.IsScorecard() {
			continue
		}
		path := "spec.properties." + prop.ID + ".scorecard"
		switch ladder, ok := ladders[prop.Scorecard]; {
		case !ok:
			issues = append(issues, Issue{
				Severity: SeverityWarning, Path: path, Line: prop.line,
				Message: fmt.Sprintf("no scorecard %q is published yet, so %s stays empty until it is", prop.Scorecard, prop.ID),
			})
		case ladder.Deleted:
			issues = append(issues, Issue{
				Severity: SeverityError, Path: path, Line: prop.line,
				Message: fmt.Sprintf("%s names scorecard %s, which is being deleted", prop.ID, prop.Scorecard),
			})
		case ladder.Blueprint != spec.Identifier:
			issues = append(issues, Issue{
				Severity: SeverityError, Path: path, Line: prop.line,
				Message: fmt.Sprintf("%s scores %s, not %s", prop.Scorecard, ladder.Blueprint, spec.Identifier),
			})
		}
	}

	return issues
}
