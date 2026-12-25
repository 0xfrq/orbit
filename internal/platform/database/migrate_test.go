package database

import "testing"

func TestEmbeddedMigrationsLoad(t *testing.T) {
	ups, err := LoadMigrations(".")
	if err != nil {
		t.Fatalf("LoadMigrations(.): %v", err)
	}
	if len(ups) != 1 || ups[0].Version != 1 || ups[0].SQL == "" {
		t.Fatalf("unexpected forward migrations: %+v", ups)
	}
	downs, err := LoadMigrations("down")
	if err != nil {
		t.Fatalf("LoadMigrations(down): %v", err)
	}
	if len(downs) != 1 || downs[0].Version != 1 || downs[0].SQL == "" {
		t.Fatalf("unexpected down migrations: %+v", downs)
	}
}
