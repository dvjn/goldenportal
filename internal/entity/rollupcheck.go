package entity

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/dvjn/goldenportal/internal/blueprint"
	"github.com/dvjn/goldenportal/internal/configdoc"
)

// CheckRollups checks a blueprint's rollups as publishing it would leave
// them: each works out over the blueprint it queries, which not yet
// published is a warning, and none, nor any compute reading rollups or
// lookups, reads itself through other rollups, such computes and the
// scorecards that read them. A blueprint without any can close such a
// loop too, as through a lookup another blueprint's compute reads, so
// every blueprint is checked, whichever is published last.
func CheckRollups(ctx context.Context, db configdoc.DB, spec blueprint.Spec) ([]configdoc.Issue, error) {
	published, err := blueprint.Published(ctx, db)
	if err != nil {
		return nil, err
	}
	refreshes := func(s blueprint.Spec) bool { return slices.ContainsFunc(s.Properties, blueprint.Property.Refreshed) }
	if !refreshes(spec) && !slices.ContainsFunc(slices.Collect(maps.Values(published)), refreshes) {
		return nil, nil
	}
	ladders, err := blueprint.Ladders(ctx, db)
	if err != nil {
		return nil, err
	}
	specs := maps.Clone(published)
	specs[spec.Identifier] = spec
	s := Schema{Blueprint: spec, Blueprints: specs, Ladders: ladders}

	var issues []configdoc.Issue
	for _, prop := range spec.Properties {
		if prop.Compute != "" && prop.Refreshed() {
			if loop := rollupLoop(specs, ladders, readNode{blueprint: spec.Identifier, property: prop.ID}); loop != "" {
				issues = append(issues, configdoc.Issue{
					Severity: configdoc.SeverityError, Path: "spec.properties." + prop.ID + ".compute",
					Message: "computed properties and rollups can't read each other in a loop, and this one reads itself: " + loop,
				})
			}
			continue
		}
		if prop.Rollup == nil {
			continue
		}
		path := "spec.properties." + prop.ID + ".rollup"
		if _, ok := specs[prop.Rollup.Query.Blueprint]; !ok {
			issues = append(issues, configdoc.Issue{
				Severity: configdoc.SeverityWarning, Path: path,
				Message: fmt.Sprintf("no blueprint %q is published yet, so %s stays empty until it is", prop.Rollup.Query.Blueprint, prop.ID),
			})
			continue
		}
		if err := CheckRollup(s, prop); err != nil {
			issues = append(issues, configdoc.Issue{Severity: configdoc.SeverityError, Path: path, Message: err.Error()})
			continue
		}
		if loop := rollupLoop(specs, ladders, readNode{blueprint: spec.Identifier, property: prop.ID}); loop != "" {
			issues = append(issues, configdoc.Issue{
				Severity: configdoc.SeverityError, Path: path,
				Message: "rollups can't read each other in a loop, and this one reads itself: " + loop,
			})
		}
	}

	return append(issues, closedLoops(published, specs, ladders, spec.Identifier)...), nil
}

// closedLoops reports the loops through other blueprints' refreshed
// properties that publishing identifier would close, going from what's
// published to specs: those its own properties are in are reported on them.
func closedLoops(published, specs map[string]blueprint.Spec, ladders map[string]blueprint.Ladder, identifier string) []configdoc.Issue {
	var issues []configdoc.Issue
	seen := map[string]bool{}
	for _, name := range slices.Sorted(maps.Keys(specs)) {
		if name == identifier {
			continue
		}
		for _, prop := range specs[name].Properties {
			if !prop.Refreshed() {
				continue
			}
			start := readNode{blueprint: name, property: prop.ID}
			loop := rollupLoop(specs, ladders, start)
			if loop == "" || rollupLoop(published, ladders, start) != "" {
				continue
			}
			// Each node of one loop finds it; report it once, and not at all
			// when it runs through one of identifier's own.
			nodes := slices.Compact(slices.Sorted(slices.Values(strings.Split(loop, " reads "))))
			own := slices.ContainsFunc(nodes, func(node string) bool { return strings.HasPrefix(node, identifier+".") })
			if key := strings.Join(nodes, "\x00"); !own && !seen[key] {
				seen[key] = true
				issues = append(issues, configdoc.Issue{
					Severity: configdoc.SeverityError, Path: "spec",
					Message: closedLoopMessage + loop,
				})
			}
		}
	}

	return issues
}

const closedLoopMessage = "computed properties and rollups can't read each other in a loop, and publishing this closes one: "

// ScorecardLoop says how a scorecard's results read themselves through
// rollups of its tiers, as ladders has it, or "" when they don't.
func ScorecardLoop(specs map[string]blueprint.Spec, ladders map[string]blueprint.Ladder, scorecard string) string {
	return rollupLoop(specs, ladders, readNode{scorecard: scorecard})
}

// readNode is a refreshed property, by its blueprint and property, or a
// scorecard's results, both of which the portal works out from what they
// read.
type readNode struct{ blueprint, property, scorecard string }

func (n readNode) String() string {
	if n.scorecard != "" {
		return "scorecard " + n.scorecard
	}

	return n.blueprint + "." + n.property
}

// rollupLoop finds a way from start back to itself through what each
// refreshed property and scorecard on it reads, and writes it out, or ""
// for none.
func rollupLoop(specs map[string]blueprint.Spec, ladders map[string]blueprint.Ladder, start readNode) string {
	visited := map[readNode]bool{}
	var path []readNode
	var walk func(n readNode) bool
	walk = func(n readNode) bool {
		for _, next := range readsOf(specs, ladders, n) {
			if next == start {
				path = append(path, n)
				return true
			}
			if visited[next] {
				continue
			}
			visited[next] = true
			if walk(next) {
				path = append(path, n)
				return true
			}
		}
		return false
	}
	if !walk(start) {
		return ""
	}
	slices.Reverse(path)
	names := make([]string, 0, len(path)+1)
	for _, n := range path {
		names = append(names, n.String())
	}

	return strings.Join(append(names, start.String()), " reads ")
}

// readsOf lists the refreshed properties and scorecards n reads.
func readsOf(specs map[string]blueprint.Spec, ladders map[string]blueprint.Ladder, n readNode) []readNode {
	var refs []Ref
	if n.scorecard != "" {
		ladder := ladders[n.scorecard]
		graded, ok := specs[ladder.Blueprint]
		if !ok || ladder.Deleted {
			return nil
		}
		refs = conditionReads(Schema{Blueprint: graded, Blueprints: specs, Ladders: ladders}, ladder.Conditions)
	} else {
		spec := specs[n.blueprint]
		prop, ok := spec.Property(n.property)
		if !ok || !prop.Refreshed() {
			return nil
		}
		refs = RefreshedReads(Schema{Blueprint: spec, Blueprints: specs, Ladders: ladders}, prop)
		// A compute reads the rollups it names on its own entity, which a
		// loop can run through as well.
		for _, id := range spec.RefreshedInputs(prop) {
			refs = append(refs, Ref{Blueprint: n.blueprint, Property: id})
		}
	}
	var out []readNode
	for _, ref := range refs {
		if ref.Scorecard != "" {
			if _, ok := ladders[ref.Scorecard]; ok {
				out = append(out, readNode{scorecard: ref.Scorecard})
			}
			continue
		}
		if prop, ok := specs[ref.Blueprint].Property(ref.Property); ok && prop.Refreshed() {
			out = append(out, readNode{blueprint: ref.Blueprint, property: ref.Property})
		}
	}

	return out
}
