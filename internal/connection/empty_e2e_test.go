//go:build e2e

package connection

import (
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync"
	"testing"

	"github.com/dvjn/goldenportal/internal/pgtest"
)

const emptyServiceYAML = `kind: Blueprint
metadata: {identifier: service, title: Service}
spec:
  properties:
    tier: {type: string}
    deploys: {type: number}
    owner: {relation: team}
  sources:
    - connection: registry
      resource: services
      entity:
        identifier: .id
        properties: {tier: .tier, deploys: ._deploys, owner: .team}
`

// TestEmptyProperties checks a sync flags a stored property no entity has,
// and only once its blueprint has entities, never a relation, however
// empty, and that one entity with a value clears it, whoever wrote it.
func TestEmptyProperties(t *testing.T) {
	var (
		mu    sync.Mutex
		items = `[]`
	)
	serve := func(body string) {
		mu.Lock()
		defer mu.Unlock()
		items = body
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		_, _ = w.Write([]byte(items))
	}))
	t.Cleanup(server.Close)

	db := pgtest.New(t)
	pgtest.Publish(t, db, "blueprint", "service", emptyServiceYAML)
	pgtest.Publish(t, db, Name, "registry", `kind: Connection
metadata: {identifier: registry, title: Registry}
spec:
  connector:
    type: http
    config:
      resources:
        services: {url: "`+server.URL+`", items: ".[]"}
`)
	syncFound := func() []EmptyProperty {
		t.Helper()
		if _, err := Sync(t.Context(), db, "registry", TriggerManual, ModeComplete); err != nil {
			t.Fatal(err)
		}
		empty, err := emptyProperties(t.Context(), db)
		if err != nil {
			t.Fatal(err)
		}
		return empty[emptyKey{"registry", "service"}]
	}

	if got := syncFound(); len(got) != 0 {
		t.Errorf("with no services, %v were found empty, want none", got)
	}

	serve(`[{"id": "a", "tier": "1"}, {"id": "b", "tier": "2"}]`)
	if got, want := syncFound(), []EmptyProperty{{Property: "deploys", Expression: "._deploys"}}; !reflect.DeepEqual(got, want) {
		t.Errorf("with no service deploying, %v were found empty, want %v", got, want)
	}

	// Another writer giving a service a value clears it on the next check,
	// without the connection running again.
	found := func() []EmptyProperty {
		t.Helper()
		if err := recheckEmpty(t.Context(), db); err != nil {
			t.Fatal(err)
		}
		empty, err := emptyProperties(t.Context(), db)
		if err != nil {
			t.Fatal(err)
		}
		return empty[emptyKey{"registry", "service"}]
	}
	exec := func(query string) {
		t.Helper()
		if _, err := db.ExecContext(t.Context(), query); err != nil {
			t.Fatal(err)
		}
	}
	if got := found(); len(got) != 1 {
		t.Fatalf("checked again with nothing changed, %v were found empty, want deploys", got)
	}
	exec(`UPDATE entities SET properties = properties || '{"deploys": 1}' WHERE identifier = 'a'`)
	if got := found(); len(got) != 0 {
		t.Errorf("checked again once another writer gave a service deploys, %v were found empty, want none", got)
	}

	// A connection no longer published keeps nothing it found.
	exec(`UPDATE entities SET properties = properties - 'deploys'`)
	if got := syncFound(); len(got) != 1 {
		t.Fatalf("synced again, %v were found empty, want deploys", got)
	}
	exec(`UPDATE config_documents SET published_version = NULL WHERE identifier = 'registry'`)
	if got := found(); len(got) != 0 {
		t.Errorf("checked again once the connection was unpublished, %v were found empty, want none", got)
	}
	exec(`UPDATE config_documents SET published_version = 1 WHERE identifier = 'registry'`)

	serve(`[{"id": "a", "tier": "1"}, {"id": "b", "tier": "2", "_deploys": 3}]`)
	if got := syncFound(); len(got) != 0 {
		t.Errorf("with one service deploying, %v were found empty, want none", got)
	}
}

// TestEmptyListProperties checks a stored property that is an empty list on
// every entity that has it is flagged as one no entity has, and clears once
// one entity has a non-empty list, while an empty string or object is a
// value.
func TestEmptyListProperties(t *testing.T) {
	var (
		mu    sync.Mutex
		items = `[]`
	)
	serve := func(body string) {
		mu.Lock()
		defer mu.Unlock()
		items = body
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		_, _ = w.Write([]byte(items))
	}))
	t.Cleanup(server.Close)

	db := pgtest.New(t)
	pgtest.Publish(t, db, "blueprint", "release", `kind: Blueprint
metadata: {identifier: release, title: Release}
spec:
  properties:
    links: {type: array}
    notes: {type: string}
    assets: {type: object}
  sources:
    - connection: registry
      resource: releases
      entity:
        identifier: .id
        properties: {links: .links, notes: .notes, assets: .assets}
`)
	pgtest.Publish(t, db, Name, "registry", `kind: Connection
metadata: {identifier: registry, title: Registry}
spec:
  connector:
    type: http
    config:
      resources:
        releases: {url: "`+server.URL+`", items: ".[]"}
`)
	syncFound := func() []EmptyProperty {
		t.Helper()
		if _, err := Sync(t.Context(), db, "registry", TriggerManual, ModeComplete); err != nil {
			t.Fatal(err)
		}
		empty, err := emptyProperties(t.Context(), db)
		if err != nil {
			t.Fatal(err)
		}
		return empty[emptyKey{"registry", "release"}]
	}
	links := []EmptyProperty{{Property: "links", Expression: ".links"}}

	serve(`[{"id": "a", "links": [], "notes": "", "assets": {}}, {"id": "b", "links": []}, {"id": "c"}]`)
	if got := syncFound(); !reflect.DeepEqual(got, links) {
		t.Errorf("with every release's links empty or absent, %v were found empty, want %v", got, links)
	}

	exec := func(query string) {
		t.Helper()
		if _, err := db.ExecContext(t.Context(), query); err != nil {
			t.Fatal(err)
		}
	}
	found := func() []EmptyProperty {
		t.Helper()
		if err := recheckEmpty(t.Context(), db); err != nil {
			t.Fatal(err)
		}
		empty, err := emptyProperties(t.Context(), db)
		if err != nil {
			t.Fatal(err)
		}
		return empty[emptyKey{"registry", "release"}]
	}
	if got := found(); !reflect.DeepEqual(got, links) {
		t.Fatalf("checked again with nothing changed, %v were found empty, want %v", got, links)
	}
	exec(`UPDATE entities SET properties = properties || '{"links": ["https://example.com"]}' WHERE identifier = 'b'`)
	if got := found(); len(got) != 0 {
		t.Errorf("checked again once a release had a link, %v were found empty, want none", got)
	}

	exec(`UPDATE entities SET properties = properties || '{"links": []}' WHERE identifier = 'b'`)
	if got := syncFound(); !reflect.DeepEqual(got, links) {
		t.Fatalf("synced once the link was gone, %v were found empty, want %v", got, links)
	}
	serve(`[{"id": "a", "links": [], "notes": "", "assets": {}}, {"id": "b", "links": ["https://example.com"]}, {"id": "c"}]`)
	if got := syncFound(); len(got) != 0 {
		t.Errorf("with one release linked, %v were found empty, want none", got)
	}
}
