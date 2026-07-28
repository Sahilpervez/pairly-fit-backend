package user

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

var createTableRe = regexp.MustCompile(`(?i)CREATE\s+TABLE\s+(?:IF\s+NOT\s+EXISTS\s+)?"?([a-z_][a-z0-9_]*)"?`)

// migrationTables scans migrations/*.up.sql for every table the app DB creates.
func migrationTables(t *testing.T) map[string]bool {
	t.Helper()

	paths, err := filepath.Glob(filepath.Join("..", "..", "migrations", "*.up.sql"))
	require.NoError(t, err)
	require.NotEmpty(t, paths, "no up-migrations found; the guard would pass vacuously")

	tables := make(map[string]bool)
	for _, p := range paths {
		b, err := os.ReadFile(p)
		require.NoError(t, err)
		for _, m := range createTableRe.FindAllStringSubmatch(string(b), -1) {
			tables[strings.ToLower(m[1])] = true
		}
	}
	return tables
}

// TestTableNames_ExistInMigrations pins GAPS #19: three TableName() overrides
// named tables no migration ever created ("user_photos",
// "user_workout_timings", "user_fitness_goals"), so any real-Postgres call
// through those models would error with "relation does not exist".
func TestTableNames_ExistInMigrations(t *testing.T) {
	tables := migrationTables(t)

	models := map[string]string{
		"Profile":       Profile{}.TableName(),
		"Photo":         Photo{}.TableName(),
		"UserInterest":  UserInterest{}.TableName(),
		"WorkoutTiming": WorkoutTiming{}.TableName(),
		"FitnessGoal":   FitnessGoal{}.TableName(),
		"Interest":      Interest{}.TableName(),
	}

	for model, table := range models {
		t.Run(model, func(t *testing.T) {
			require.True(t, tables[table],
				"%s.TableName() returns %q, which no migrations/*.up.sql CREATE TABLE defines", model, table)
		})
	}
}
