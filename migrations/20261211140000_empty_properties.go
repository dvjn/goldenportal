package migrations

import "gofr.dev/pkg/gofr/migration"

func emptyProperties() migration.Migrate {
	return migration.Migrate{
		UP: func(d migration.Datasource) error {
			// The stored properties a connection's sources map that no entity of
			// their blueprint has, as its latest run found, so blueprint and
			// connection pages can warn of a mapping that reads nothing without
			// scanning entities themselves.
			_, err := d.SQL.Exec(`CREATE TABLE empty_properties (
				connection_id uuid NOT NULL REFERENCES config_documents (id) ON DELETE CASCADE,
				blueprint_id  uuid NOT NULL REFERENCES config_documents (id) ON DELETE CASCADE,
				property      text NOT NULL,
				expression    text NOT NULL,
				PRIMARY KEY (connection_id, blueprint_id, property, expression)
			)`)

			return err
		},
	}
}
