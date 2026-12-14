package blueprint

import (
	"context"
	"fmt"
	"math"
	"net/mail"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/dvjn/goldenportal/internal/jq"
)

// Entity is an entity's data. Connections write relations among the
// properties; ValidateEntity moves them to Relations, which are stored apart
// so lookups across entities stay cheap. Values are as decoded from JSON:
// numbers are float64.
type Entity struct {
	Identifier string         `json:"identifier"`
	Title      string         `json:"title"`
	Properties map[string]any `json:"properties"`
	Relations  map[string]any `json:"relations"`
}

// MaxEntityIdentifier caps entity identifiers, which come from other systems.
const MaxEntityIdentifier = 255

// MaxEntityTitle caps entity titles, in bytes: an index sorts by them, and
// an index entry can't exceed a few kilobytes.
const MaxEntityTitle = 1000

const ellipsis = "…"

// TruncateTitle cuts a title longer than MaxEntityTitle on a character
// boundary, ending it with an ellipsis, so it fits. It reports whether it
// cut the title.
func TruncateTitle(title string) (string, bool) {
	if len(title) <= MaxEntityTitle {
		return title, false
	}
	cut := MaxEntityTitle - len(ellipsis)
	for cut > 0 && !utf8.RuneStart(title[cut]) {
		cut--
	}

	return strings.TrimRightFunc(title[:cut], unicode.IsSpace) + ellipsis, true
}

// ValidateEntity checks an entity against the blueprint and returns it
// cleaned up: nulls dropped, the title defaulted and cut to fit and
// relations moved to Relations as a string or a list of strings. It reports
// whether it cut the title, and returns every problem it finds.
func (s Spec) ValidateEntity(in Entity) (_ Entity, titleCut bool, _ []string) {
	var problems []string
	add := func(format string, args ...any) { problems = append(problems, fmt.Sprintf(format, args...)) }

	out := Entity{
		Identifier: in.Identifier, Title: strings.TrimSpace(in.Title),
		Properties: map[string]any{}, Relations: map[string]any{},
	}
	switch {
	case strings.TrimSpace(in.Identifier) == "":
		add("identifier is missing")
	case len(in.Identifier) > MaxEntityIdentifier:
		add("identifier is longer than %d characters", MaxEntityIdentifier)
	case strings.ContainsFunc(in.Identifier, unicode.IsControl):
		add("identifier contains control characters")
	}
	if out.Title == "" {
		out.Title = in.Identifier
	}
	out.Title, titleCut = TruncateTitle(out.Title)

	for key, value := range in.Properties {
		if value == nil {
			continue
		}
		prop, ok := s.property(key)
		if !ok {
			add("%s has no property %q", s.Identifier, key)
			continue
		}
		if prop.Derived() {
			add("properties.%s is worked out by the portal, so it can't be written", key)
			continue
		}
		if prop.IsRelation() {
			targets, ok := relationTargets(value, prop.Many)
			switch {
			case !ok && prop.Many:
				add("properties.%s must be a list of %s identifiers", key, prop.Relation)
			case !ok:
				add("properties.%s must be a %s identifier", key, prop.Relation)
			case len(targets) == 0:
			case prop.Many:
				out.Relations[key] = targets
			default:
				out.Relations[key] = targets[0]
			}
			continue
		}
		for _, problem := range checkValue(prop.Type, prop.Format, prop.Enum, prop.Items, value) {
			add("properties.%s %s", key, problem)
		}
		if text, ok := value.(string); ok && prop.Type == "string" {
			if prop.Pattern != "" && !regexp.MustCompile(prop.Pattern).MatchString(text) {
				add("properties.%s doesn't match the pattern %s", key, prop.Pattern)
			}
			length := len([]rune(text))
			if prop.MinLength != nil && length < *prop.MinLength {
				add("properties.%s is shorter than %d characters", key, *prop.MinLength)
			}
			if prop.MaxLength != nil && length > *prop.MaxLength {
				add("properties.%s is longer than %d characters", key, *prop.MaxLength)
			}
		}
		if number, ok := value.(float64); ok {
			if prop.Minimum != nil && number < *prop.Minimum {
				add("properties.%s is less than %v", key, *prop.Minimum)
			}
			if prop.Maximum != nil && number > *prop.Maximum {
				add("properties.%s is more than %v", key, *prop.Maximum)
			}
		}
		out.Properties[key] = value
	}
	for _, prop := range s.Properties {
		_, stored := out.Properties[prop.ID]
		_, related := out.Relations[prop.ID]
		if prop.Required && !prop.Derived() && !stored && !related {
			add("properties.%s is required", prop.ID)
		}
	}

	slices.Sort(problems)

	return out, titleCut, problems
}

// Compute evaluates the computed properties against an entity, flat as
// paths see it: its properties and relations beside identifier, title and
// blueprint, and the computes it names, worked out before it. A value
// that fails or doesn't match its type is left out, with the reason.
// Those reading a rollup or lookup are left to ComputeRefreshed.
func (s Spec) Compute(ctx context.Context, entity Entity) (map[string]any, []string) {
	return s.compute(ctx, entity, nil, nil, s.written)
}

// ComputeRefreshed evaluates the computed properties reading a rollup or
// lookup, in the order RefreshOrder gives, as Compute does the others,
// with values beside the entity's own: those computed as it was written
// and its rollups, which each sees, and its looked-up values, which each
// sees only those of it names.
func (s Spec) ComputeRefreshed(ctx context.Context, entity Entity, values, lookups map[string]any, order []ComputeStep) (map[string]any, []string) {
	return s.compute(ctx, entity, values, lookups, order)
}

// ComputeStep is a compute in the order computes are worked out in, with
// what it names of the computes worked out with it, before it, and of the
// lookups.
type ComputeStep struct {
	Property
	Names []string
}

func (s Spec) compute(ctx context.Context, entity Entity, known, lookups map[string]any, steps []ComputeStep) (map[string]any, []string) {
	values := map[string]any{}
	var problems []string

	input := make(map[string]any, len(entity.Properties)+len(entity.Relations)+len(known)+3)
	for key, value := range entity.Properties {
		input[key] = value
	}
	for key, value := range relationsForJQ(entity.Relations) {
		input[key] = value
	}
	for key, value := range known {
		input[key] = value
	}
	input["identifier"], input["title"], input["blueprint"] = entity.Identifier, entity.Title, s.Identifier
	for _, step := range steps {
		value, err := evaluateWith(ctx, step, input, values, lookups)
		if err != nil {
			problems = append(problems, fmt.Sprintf("properties.%s: %v", step.ID, err))
			continue
		}
		if value == nil {
			continue
		}
		if wrong := checkValue(step.Type, step.Format, nil, step.Items, value); len(wrong) > 0 {
			problems = append(problems, fmt.Sprintf("properties.%s %s", step.ID, wrong[0]))
			continue
		}
		values[step.ID] = value
	}

	return values, problems
}

// evaluateWith runs a compute over input with the values of the computes
// and lookups it names added, and only those, so what it gives never
// depends on which others come before it or what they look up.
func evaluateWith(ctx context.Context, step ComputeStep, input, values, lookups map[string]any) (any, error) {
	type kept struct {
		value any
		ok    bool
	}
	before := make(map[string]kept, len(step.Names))
	for _, name := range step.Names {
		value, ok := input[name]
		before[name] = kept{value, ok}
		if worked, ok := values[name]; ok {
			input[name] = worked
		} else if looked, ok := lookups[name]; ok {
			input[name] = looked
		} else {
			delete(input, name)
		}
	}
	defer func() {
		for name, was := range before {
			if was.ok {
				input[name] = was.value
			} else {
				delete(input, name)
			}
		}
	}()

	return evaluate(ctx, step.Compute, input)
}

// RefreshOrder lists the computes worked out at refresh, each after the
// ones of them it names. A refresh works it out once, for every entity.
func (s Spec) RefreshOrder() []ComputeStep { return s.computeOrder(true) }

// computeOrder lists the computes worked out after each sync, or those
// worked out as entities are written, each after the ones of them it
// names. Publishing refuses computes naming each other in a loop; one
// left over runs in the order written.
func (s Spec) computeOrder(afterSync bool) []ComputeStep {
	var pending []Property
	for _, prop := range s.Properties {
		if prop.Compute != "" && prop.AfterSync == afterSync {
			pending = append(pending, prop)
		}
	}
	names := func(prop Property, among []Property) []string {
		var ids []string
		for _, other := range among {
			if other.ID != prop.ID && slices.Contains(prop.reads, other.ID) {
				ids = append(ids, other.ID)
			}
		}
		return ids
	}
	all := slices.Clone(pending)
	if afterSync {
		for _, prop := range s.Properties {
			if prop.Lookup != "" {
				all = append(all, prop)
			}
		}
	}
	ordered := make([]ComputeStep, 0, len(pending))
	for len(pending) > 0 {
		at := max(slices.IndexFunc(pending, func(prop Property) bool { return len(names(prop, pending)) == 0 }), 0)
		ordered = append(ordered, ComputeStep{Property: pending[at], Names: names(pending[at], all)})
		pending = slices.Delete(pending, at, at+1)
	}

	return ordered
}

// RefreshedInputs lists the lookups, rollups and computes worked out
// after each sync that a compute reads by name, in the order the
// blueprint has them: what's only known once the portal has worked it out
// after a sync.
func (s Spec) RefreshedInputs(prop Property) []string {
	if prop.Compute == "" {
		return nil
	}
	var names []string
	for _, other := range s.Properties {
		refreshed := other.Lookup != "" || other.Rollup != nil || other.Compute != "" && other.AfterSync
		if refreshed && other.ID != prop.ID && slices.Contains(prop.reads, other.ID) {
			names = append(names, other.ID)
		}
	}

	return names
}

// markAfterSync marks the computes reading a lookup or rollup, directly or
// through other computes so marked.
func markAfterSync(spec Spec) {
	for changed := true; changed; {
		changed = false
		for i, prop := range spec.Properties {
			if !prop.AfterSync && len(spec.RefreshedInputs(prop)) > 0 {
				spec.Properties[i].AfterSync, changed = true, true
			}
		}
	}
}

// checkComputeLoops refuses computes reading each other in a loop, which
// leaves none of them an order to be worked out in.
func (p *parser) checkComputeLoops(spec Spec) {
	reads := func(prop Property) []string {
		var ids []string
		for _, other := range spec.Properties {
			if other.Compute != "" && other.ID != prop.ID && slices.Contains(prop.reads, other.ID) {
				ids = append(ids, other.ID)
			}
		}
		return ids
	}
	reported := map[string]bool{}
	for _, prop := range spec.Properties {
		if prop.Compute == "" || reported[prop.ID] {
			continue
		}
		loop := computeLoop(prop.ID, func(id string) []string { other, _ := spec.Property(id); return reads(other) })
		if loop == nil {
			continue
		}
		for _, id := range loop {
			reported[id] = true
		}
		p.Issues = append(p.Issues, Issue{
			Severity: SeverityError, Path: "spec.properties." + prop.ID + ".compute", Line: prop.line,
			Message: "computed properties can't read each other in a loop, and this one reads itself: " + strings.Join(append(loop, prop.ID), " reads "),
		})
	}
}

// computeLoop finds a way from start back to itself through what each
// compute reads, as the computes on it, start first, or nil for none.
func computeLoop(start string, reads func(string) []string) []string {
	visited := map[string]bool{}
	var path []string
	var walk func(id string) bool
	walk = func(id string) bool {
		path = append(path, id)
		for _, next := range reads(id) {
			if next == start {
				return true
			}
			if !visited[next] {
				visited[next] = true
				if walk(next) {
					return true
				}
			}
		}
		path = path[:len(path)-1]
		return false
	}
	if walk(start) {
		return path
	}

	return nil
}

// evaluate runs a jq expression and returns its first result.
func evaluate(ctx context.Context, expression string, input any) (any, error) {
	code, err := jq.Compile(expression)
	if err != nil {
		return nil, err
	}
	value, _, err := code.First(ctx, jq.DefaultTimeout, input)

	return value, err
}

// relationsForJQ gives gojq values it understands: []any, not []string.
func relationsForJQ(relations map[string]any) map[string]any {
	out := make(map[string]any, len(relations))
	for key, value := range relations {
		if targets, ok := value.([]string); ok {
			list := make([]any, len(targets))
			for i, target := range targets {
				list[i] = target
			}
			value = list
		}
		out[key] = value
	}

	return out
}

func relationTargets(value any, many bool) ([]string, bool) {
	if !many {
		target, ok := value.(string)
		if !ok {
			return nil, false
		}
		if target == "" {
			return nil, true
		}
		return []string{target}, true
	}

	var items []any
	switch v := value.(type) {
	case []any:
		items = v
	case []string:
		for _, target := range v {
			items = append(items, target)
		}
	default:
		return nil, false
	}
	targets := []string{}
	for _, item := range items {
		target, ok := item.(string)
		if !ok {
			return nil, false
		}
		if target != "" && !slices.Contains(targets, target) {
			targets = append(targets, target)
		}
	}

	return targets, true
}

// checkValue checks a value against a type, format and enum, returning what's wrong.
func checkValue(valueType, format string, enum []any, items *Items, value any) []string {
	switch valueType {
	case "string":
		text, ok := value.(string)
		if !ok {
			return []string{"must be a string"}
		}
		if problem := checkFormat(format, text); problem != "" {
			return []string{problem}
		}
	case "number", "integer":
		number, ok := value.(float64)
		if !ok {
			return []string{"must be a number"}
		}
		if valueType == "integer" && number != math.Trunc(number) {
			return []string{"must be a whole number"}
		}
	case "boolean":
		if _, ok := value.(bool); !ok {
			return []string{"must be true or false"}
		}
	case "object":
		if _, ok := value.(map[string]any); !ok {
			return []string{"must be an object"}
		}
	case "array":
		list, ok := value.([]any)
		if !ok {
			return []string{"must be a list"}
		}
		if items == nil {
			return nil
		}
		var problems []string
		for i, item := range list {
			for _, problem := range checkValue(items.Type, items.Format, items.Enum, nil, item) {
				problems = append(problems, fmt.Sprintf("item %d %s", i+1, problem))
			}
		}
		return problems
	}
	if len(enum) > 0 && !slices.Contains(enum, value) {
		return []string{fmt.Sprintf("must be one of %v", enum)}
	}

	return nil
}

func checkFormat(format, text string) string {
	switch format {
	case "date":
		if _, err := time.Parse(time.DateOnly, text); err != nil {
			return "must be a date like 2026-10-25"
		}
	case "date-time":
		if _, err := time.Parse(time.RFC3339, text); err != nil {
			return "must be a date and time like 2026-10-25T14:30:00Z"
		}
	case "uri":
		if u, err := url.Parse(text); err != nil || u.Scheme == "" {
			return "must be an absolute URI"
		}
	case "email":
		if _, err := mail.ParseAddress(text); err != nil {
			return "must be an email address"
		}
	}

	return ""
}
