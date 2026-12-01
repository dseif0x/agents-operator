package store

import (
	"io/fs"
	"strconv"
	"strings"
	"testing"
)

// TestMigrationVersions keeps the embedded migrations loadable: goose
// refuses to start when two files carry the same version, and that only
// shows against a real database. Two pull requests that each add "the next"
// migration merge without a conflict, so this test is what notices.
func TestMigrationVersions(t *testing.T) {
	names, err := fs.Glob(migrationsFS, "migrations/*.sql")
	if err != nil {
		t.Fatal(err)
	}
	if len(names) == 0 {
		t.Fatal("no migrations embedded")
	}
	seen := map[int]string{}
	highest := 0
	for _, name := range names {
		file := strings.TrimPrefix(name, "migrations/")
		prefix, _, ok := strings.Cut(file, "_")
		version, err := strconv.Atoi(prefix)
		if !ok || err != nil || version < 1 {
			t.Errorf("%s: the name has to start with a version, like 00001_init.sql", file)
			continue
		}
		if other, dup := seen[version]; dup {
			t.Errorf("version %d is used twice: %s and %s", version, other, file)
		}
		seen[version] = file
		highest = max(highest, version)
	}
	// No gaps either: a gap is how a renumbering that missed a file looks.
	for v := 1; v <= highest; v++ {
		if _, ok := seen[v]; !ok {
			t.Errorf("version %d is missing between 1 and %d", v, highest)
		}
	}
}
