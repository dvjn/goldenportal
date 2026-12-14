package migrations

import "gofr.dev/pkg/gofr/migration"

func addEntityDerived() migration.Migrate {
	return migration.Migrate{
		UP: func(d migration.Datasource) error {
			statements := []string{
				// Values worked out from other entities live apart from what
				// connections write, so a connection's upsert never overwrites
				// them and the refresher never touches what connections wrote.
				`ALTER TABLE entities ADD COLUMN derived jsonb NOT NULL DEFAULT '{}'::jsonb`,
				`CREATE INDEX entities_derived_idx ON entities USING gin (derived jsonb_path_ops)`,
			}
			for _, statement := range statements {
				if _, err := d.SQL.Exec(statement); err != nil {
					return err
				}
			}

			return nil
		},
	}
}
