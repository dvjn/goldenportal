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
// published is a warning, and none reads itself through other rollups and
// the scorecards that read them.
func CheckRollups(ctx context.Context, db configdoc.DB, spec blueprint.Spec) ([]configdoc.Issue, error) {
	if !slices.ContainsFunc(spec.Properties, blueprint.Property.Refreshed) {
		return nil, nil
	}
	published, err := blueprint.Published(ctx, db)
	if err != nil {
		return nil, err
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

	return issues, nil
}

// ScorecardLoop says how a scorecard's results read themselves through
// rollups of its tiers, as ladders has it, or "" when they don't.
func ScorecardLoop(specs map[string]blueprint.Spec, ladders map[string]blueprint.Ladder, scorecard string) string {
	return rollupLoop(specs, ladders, readNode{scorecard: scorecard})
}

// readNode is a rollup, by its blueprint and property, or a scorecard's
// results, both of which the portal works out from what they read.
type readNode struct{ blueprint, property, scorecard string }

func (n readNode) String() string {
	if n.scorecard != "" {
		return "scorecard " + n.scorecard
	}

	return n.blueprint + "." + n.property
}

// rollupLoop finds a way from start back to itself through what each
// rollup and scorecard on it reads, and writes it out, or "" for none.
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

// readsOf lists the rollups and scorecards n reads.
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
		if !ok || prop.Rollup == nil {
			return nil
		}
		refs = RollupReads(Schema{Blueprint: spec, Blueprints: specs, Ladders: ladders}, prop)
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
