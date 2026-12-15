package main

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/kristianwind/yggdrasil/internal/config"
	"github.com/kristianwind/yggdrasil/internal/db"
	"github.com/kristianwind/yggdrasil/internal/panelbackup"
)

func TestMigrationAndRestoreKeepPlaintextPrivate(t *testing.T) {
	cfgPath, dbPath := fixture(t, false, 0)
	out := filepath.Join(t.TempDir(), "migration.tar.gz")
	if err := os.WriteFile(out, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(out, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := migrateExport([]string{"--config", cfgPath, "-o", out}); err != nil {
		t.Fatal(err)
	}

	cfg, err := config.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	database, err := db.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	var enc bytes.Buffer
	err = panelbackup.Create(cfg, database, "test", &enc)
	database.Close()
	if err != nil {
		t.Fatal(err)
	}
	archive := filepath.Join(t.TempDir(), "panel.enc")
	if err := os.WriteFile(archive, enc.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dbPath, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := runPanelRestore([]string{"--config", cfgPath, "-i", archive, "--passphrase", "test", "--apply"}); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{out, dbPath, dbPath + ".before-restore"} {
		fi, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if fi.Size() == 0 || fi.Mode().Perm() != 0o600 {
			t.Errorf("%s: got %d bytes, mode %04o, want a nonempty private file", path, fi.Size(), fi.Mode().Perm())
		}
	}
}
