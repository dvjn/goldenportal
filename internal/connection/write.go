package connection

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/dvjn/goldenportal/internal/blueprint"
	"github.com/dvjn/goldenportal/internal/configdoc"
	"github.com/dvjn/goldenportal/internal/entity"
)

// EntityError is why an entity couldn't be written or deleted.
type EntityError struct{ Problems []string }

func (e EntityError) Error() string { return strings.Join(e.Problems, "; ") }

// writableID returns the row ID of a published connection that doesn't
// pull, which others, such as actions, write entities as.
func writableID(ctx context.Context, db configdoc.DB, name string) (string, error) {
	store := configdoc.NewStore(db, Name)
	record, err := store.Get(ctx, name)
	if errors.Is(err, configdoc.ErrNotFound) || (err == nil && !record.Published()) {
		return "", EntityError{[]string{"no connection " + name + " is published"}}
	}
	if err != nil {
		return "", err
	}
	spec, _ := Parse(record.PublishedSource)
	if problem := Writable(spec); problem != "" {
		return "", EntityError{[]string{problem}}
	}

	return store.PublishedID(ctx, name)
}

// Writable reports a problem when others can't write entities as the
// connection, for documents that do. One that pulls can't be written,
// since its next complete sync would delete what they wrote.
func Writable(spec Spec) string {
	if spec.Pulls {
		return "the " + spec.Identifier + " connection pulls its data, so nothing else can write it; name a connection that doesn't pull"
	}

	return ""
}

// WriteEntity validates an entity and writes it as a connection, for the
// action run actionRun, which the connection records as a run of its own.
// With merge, the properties it leaves out keep their stored values. It
// returns the outcome: created, updated or unchanged.
func WriteEntity(ctx context.Context, db configdoc.DB, actionRun, connection, blueprintName string, e blueprint.Entity, merge bool) (string, error) {
	started := time.Now().UTC()
	connectionID, err := writableID(ctx, db, connection)
	if err != nil {
		return "", err
	}
	w, err := writeEntity(ctx, db, connectionID, blueprintName, e, merge)

	return w.outcome, recordAction(ctx, db, connectionID, actionRun, started, blueprintName, e.Identifier, w, err)
}

func writeEntity(ctx context.Context, db configdoc.DB, connectionID, blueprintName string, e blueprint.Entity, merge bool) (written, error) {
	published, err := blueprint.Published(ctx, db)
	if err != nil {
		return written{}, err
	}
	spec, ok := published[blueprintName]
	if !ok {
		return written{}, EntityError{[]string{"no blueprint " + blueprintName + " is published"}}
	}
	blueprintID, err := configdoc.NewStore(db, blueprint.Name).PublishedID(ctx, blueprintName)
	if err != nil {
		return written{}, err
	}

	store := entity.NewStore(db)
	if merge {
		existing, err := store.Get(ctx, blueprintName, e.Identifier)
		switch {
		case errors.Is(err, entity.ErrNotFound):
		case err != nil:
			return written{}, err
		default:
			properties := map[string]any{}
			for _, prop := range spec.Properties {
				if value, ok := existing.Properties[prop.ID]; ok && !prop.Derived() {
					properties[prop.ID] = value
				}
			}
			for key, value := range e.Properties {
				properties[key] = value
			}
			e.Properties = properties
			if e.Title == "" {
				e.Title = existing.Title
			}
		}
	}

	clean, titleCut, problems := spec.ValidateEntity(e)
	if len(problems) > 0 {
		return written{}, EntityError{problems}
	}
	computed, _ := spec.Compute(ctx, clean)
	w := entity.Write{BlueprintID: blueprintID, Entity: clean, Computed: computed, OccurredAt: spec.RetainedAt(clean)}
	outcome, err := store.Upsert(ctx, connectionID, w)
	var owned entity.OwnedError
	if errors.As(err, &owned) {
		return written{}, EntityError{[]string{owned.Error()}}
	}

	return written{outcome: outcome, titleCut: titleCut}, err
}

// written is what an action's write did to its entity.
type written struct {
	outcome  string
	titleCut bool
}

// RemoveEntity deletes an entity a connection wrote, for the action run
// actionRun, which the connection records as a run of its own.
func RemoveEntity(ctx context.Context, db configdoc.DB, actionRun, connection, blueprintName, identifier string) error {
	started := time.Now().UTC()
	connectionID, err := writableID(ctx, db, connection)
	if err != nil {
		return err
	}
	err = removeEntity(ctx, db, connectionID, blueprintName, identifier)

	return recordAction(ctx, db, connectionID, actionRun, started, blueprintName, identifier, written{outcome: deleted}, err)
}

// deleted is RemoveEntity's outcome when it records the run.
const deleted = "deleted"

func removeEntity(ctx context.Context, db configdoc.DB, connectionID, blueprintName, identifier string) error {
	blueprintID, err := configdoc.NewStore(db, blueprint.Name).PublishedID(ctx, blueprintName)
	if errors.Is(err, configdoc.ErrNotFound) {
		return EntityError{[]string{"no blueprint " + blueprintName + " is published"}}
	}
	if err != nil {
		return err
	}
	err = entity.NewStore(db).Delete(ctx, blueprintID, connectionID, identifier)
	var owned entity.OwnedError
	switch {
	case errors.Is(err, entity.ErrNotFound):
		return EntityError{[]string{fmt.Sprintf("there's no %s %s", blueprintName, identifier)}}
	case errors.As(err, &owned):
		return EntityError{[]string{owned.Error()}}
	}

	return err
}

// recordAction records an action's write as a run of the connection, so its
// history shows what actions changed. A write the entity's problems stopped is
// a run with one failed item; any other error is returned without a run.
func recordAction(ctx context.Context, db configdoc.DB, connectionID, actionRun string, started time.Time,
	blueprintName, identifier string, w written, err error,
) error {
	var entityErr EntityError
	if err != nil && !errors.As(err, &entityErr) {
		return err
	}
	run := &Run{StartedAt: started, Trigger: TriggerAction, Mode: ModeIncremental, ActionRun: actionRun, Received: 1, Errors: []RunError{}}
	switch {
	case err != nil:
		run.Failed = 1
		run.Errors = []RunError{{Blueprint: blueprintName, Identifier: identifier, Problems: entityErr.Problems}}
	case w.outcome == entity.Created, w.outcome == entity.Updated:
		if w.outcome == entity.Created {
			run.Created = 1
		} else {
			run.Updated = 1
		}
		if w.titleCut {
			run.cutTitle(blueprintName, identifier)
			run.Warning = run.cutTitlesWarning()
		}
	case w.outcome == deleted:
		run.Deleted = 1
	default:
		run.Unchanged = 1
	}
	if recordErr := NewStore(db).RecordRun(ctx, connectionID, "", run); recordErr != nil {
		return recordErr
	}
	if run.Created+run.Updated+run.Deleted > 0 {
		entity.Changed(ctx, db, blueprintName)
	}

	return err
}
