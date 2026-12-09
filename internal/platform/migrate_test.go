package platform

import (
	"os"
	"testing"
	"testing/fstest"
)

func TestRepositoryMigrationsIncludeSimulatedOfframpRetirementVersion(t *testing.T) {
	migrations, err := DiscoverMigrations(os.DirFS("../../migrations"))
	if err != nil {
		t.Fatalf("DiscoverMigrations() error = %v", err)
	}
	if len(migrations) < 16 {
		t.Fatalf("migration count = %d, want at least 16", len(migrations))
	}
	var found000016, found000019 bool
	for _, m := range migrations {
		if m.Version == 16 && m.Name == "simulated_offramp_retirement" {
			found000016 = m.UpSQL != "" && m.DownSQL != ""
		}
		if m.Version == 19 && m.Name == "kxlm_orders_and_stellar_transactions" {
			found000019 = m.UpSQL != "" && m.DownSQL != ""
		}
		if m.Version == 20 && m.Name == "offramp_deposit_reconciliation" {
			_ = m
		}
	}
	if !found000016 {
		t.Fatal("expected migration 000016 simulated_offramp_retirement with up and down SQL")
	}
	if !found000019 {
		t.Fatal("expected migration 000019 kxlm_orders_and_stellar_transactions with up and down SQL")
	}
	last := migrations[len(migrations)-1]
	if last.Version < 20 {
		t.Fatalf("last migration = %d %s, want at least version 20", last.Version, last.Name)
	}
}

func TestDiscoverMigrationsRequiresOrderedPairs(t *testing.T) {
	migrationFS := fstest.MapFS{
		"000002_second.up.sql":   {Data: []byte("select 2")},
		"000002_second.down.sql": {Data: []byte("select -2")},
		"000001_first.up.sql":    {Data: []byte("select 1")},
		"000001_first.down.sql":  {Data: []byte("select -1")},
	}

	migrations, err := DiscoverMigrations(migrationFS)
	if err != nil {
		t.Fatal(err)
	}
	if len(migrations) != 2 || migrations[0].Version != 1 || migrations[1].Version != 2 {
		t.Fatalf("migrations = %#v", migrations)
	}
	if migrations[0].Checksum == "" || migrations[0].UpSQL != "select 1" {
		t.Fatalf("first migration = %#v", migrations[0])
	}
}

func TestDiscoverMigrationsRejectsMissingDownFile(t *testing.T) {
	migrationFS := fstest.MapFS{
		"000001_first.up.sql": {Data: []byte("select 1")},
	}

	if _, err := DiscoverMigrations(migrationFS); err == nil {
		t.Fatal("DiscoverMigrations() error = nil")
	}
}

func TestDiscoverMigrationsRejectsVersionGap(t *testing.T) {
	migrationFS := fstest.MapFS{
		"000002_second.up.sql":   {Data: []byte("select 2")},
		"000002_second.down.sql": {Data: []byte("select -2")},
	}

	if _, err := DiscoverMigrations(migrationFS); err == nil {
		t.Fatal("DiscoverMigrations() error = nil")
	}
}
