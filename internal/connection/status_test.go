package connection

import (
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dvjn/goldenportal/internal/blueprint"
)

func TestStatuses(t *testing.T) {
	service, _ := blueprint.Parse(serviceYAML)
	published := map[string]blueprint.Spec{"service": service}
	ran := Run{ID: 7, StartedAt: time.Unix(0, 0), Trigger: "push", Failed: 1}
	got := statuses(
		map[string]string{"inventory": inventoryYAML},
		published,
		map[string]Run{"inventory": ran, "deleted": {ID: 1}},
		map[string]map[string]int{"inventory": {"service": 3, "legacy": 2}},
		// A run found .tier empty when the source read .level instead.
		map[emptyKey][]EmptyProperty{{"inventory", "service"}: {{Property: "tier", Expression: ".level"}, {Property: "tier", Expression: ".tier"}}},
	)

	want := []Status{{
		Connection: "inventory",
		LastRun:    &ran,
		// legacy is no longer read, but its entities are still the connection's.
		Feeds: []Feed{{Blueprint: "service", Title: "Service", Entities: 3}, {Blueprint: "legacy", Title: "legacy", Entities: 2}},
		Sources: []ReadSource{{
			Resource: "services", Blueprint: "service", Title: "Service", Mode: blueprint.SourceReconcile,
			Empty: []EmptyProperty{{Property: "tier", Expression: ".tier"}},
		}},
	}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("statuses() = %+v, want %+v", got, want)
	}

	never := statuses(map[string]string{"inventory": inventoryYAML}, published, nil, nil, nil)
	if never[0].LastRun != nil || never[0].Feeds[0] != (Feed{Blueprint: "service", Title: "Service"}) {
		t.Errorf("never run = %+v", never)
	}
}

func TestUsedSources(t *testing.T) {
	service, _ := blueprint.Parse(serviceYAML)
	at := time.Unix(60, 0)
	got := usedSources(service, map[string]string{"inventory": "Inventory"}, map[string]lastRun{"inventory": {at: at, outcome: "warnings"}},
		map[emptyKey][]EmptyProperty{{"inventory", "service"}: {{Property: "tier", Expression: ".tier"}}, {"inventory", "team"}: {{Property: "tier", Expression: ".tier"}}})
	want := []UsedSource{{
		Connection: "inventory", Title: "Inventory", Resource: "services", Mode: blueprint.SourceReconcile, LastRunAt: &at, LastRunOutcome: "warnings",
		Empty: []EmptyProperty{{Property: "tier", Expression: ".tier"}},
	}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("usedSources() = %+v, want %+v", got, want)
	}

	never := usedSources(service, nil, nil, nil)
	if never[0].Title != "inventory" || never[0].LastRunAt != nil {
		t.Errorf("never run = %+v", never)
	}
}

// TestMappedStored checks only stored properties are checked for being
// empty: not relations, nor what the portal works out, even when a source
// maps them, as one with issues may.
func TestMappedStored(t *testing.T) {
	service, _ := blueprint.Parse(`
kind: Blueprint
metadata: {identifier: service, title: Service}
spec:
  properties:
    tier: {type: string}
    owner: {relation: team}
    loud: {type: string, compute: .properties.tier | ascii_upcase}
    lead: {lookup: owner.lead}
  sources:
    - connection: inventory
      resource: services
      entity:
        identifier: .id
        properties: {tier: .tier, owner: .team, loud: .tier, lead: .lead}
`)
	service.ID = "b1"
	spec, _ := Parse(inventoryYAML)
	spec.AddSources(map[string]blueprint.Spec{"service": service})
	if got := len(spec.sources[0].Entity.Properties); got != 4 {
		t.Fatalf("the source maps %d properties, want 4", got)
	}
	if got, want := spec.mappedStored(map[string]blueprint.Spec{"service": service}), []mappedProperty{{"b1", "tier", ".tier"}}; !slices.Equal(got, want) {
		t.Errorf("mappedStored() = %v, want only tier", got)
	}
}

// TestEmptyIn checks what a check found stops showing once the source maps
// the property differently, the property is no longer stored, or its
// connection is no longer published.
func TestEmptyIn(t *testing.T) {
	service, _ := blueprint.Parse(serviceYAML)
	found := map[emptyKey][]EmptyProperty{{"inventory", "service"}: {{Property: "tier", Expression: ".tier"}}}
	if got := usedSources(service, map[string]string{"inventory": "Inventory"}, nil, found)[0].Empty; len(got) != 1 {
		t.Fatalf("as found, it shows %v", got)
	}

	changed, _ := blueprint.Parse(strings.Replace(serviceYAML, "tier: .tier", "tier: .level", 1))
	computed, _ := blueprint.Parse(strings.Replace(serviceYAML, "tier: {type: string}", "tier: {type: string, compute: .identifier}", 1))
	for name, test := range map[string]struct {
		spec   blueprint.Spec
		titles map[string]string
	}{
		"expression changed":     {changed, map[string]string{"inventory": "Inventory"}},
		"property computed":      {computed, map[string]string{"inventory": "Inventory"}},
		"connection unpublished": {service, map[string]string{}},
	} {
		if got := usedSources(test.spec, test.titles, nil, found)[0].Empty; len(got) != 0 {
			t.Errorf("with the %s, it still shows %v", name, got)
		}
	}
}
