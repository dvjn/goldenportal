package migrations

import "gofr.dev/pkg/gofr/migration"

func countPendingChecks() migration.Migrate {
	return migration.Migrate{
		UP: func(d migration.Datasource) error {
			// Results written before checks could be pending had none.
			_, err := d.SQL.Exec(`ALTER TABLE scorecard_results ADD COLUMN pending integer NOT NULL DEFAULT 0`)
			return err
		},
	}
}
