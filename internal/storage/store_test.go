package storage

import (
	"crypto/rand"
	"encoding/hex"
	"os"
	"testing"
	"time"

	"bootimus/internal/models"

	"gorm.io/gorm"
)

func TestSQLiteUserLookupWaitsForImageWrite(t *testing.T) {
	store, err := NewSQLiteStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	if err := store.AutoMigrate(); err != nil {
		t.Fatal(err)
	}
	const username = "test-admin"
	if err := store.CreateUser(&models.User{Username: username, Enabled: true, IsAdmin: true}); err != nil {
		t.Fatal(err)
	}
	db, err := store.db.DB()
	if err != nil {
		t.Fatal(err)
	}
	tx := store.db.Begin()
	if tx.Error != nil {
		t.Fatal(tx.Error)
	}
	defer tx.Rollback()
	if err := tx.Create(&models.Image{Name: "Test ISO", Filename: "test.iso", Extracted: true}).Error; err != nil {
		t.Fatal(err)
	}

	result := make(chan error, 1)
	go func() {
		_, err := store.GetUser(username)
		result <- err
	}()

	ticker := time.NewTicker(time.Millisecond)
	defer ticker.Stop()
	timeout := time.NewTimer(2 * time.Second)
	defer timeout.Stop()
	for db.Stats().WaitCount == 0 {
		select {
		case err := <-result:
			t.Fatalf("session lookup ran on another connection during the image write: %v", err)
		case <-timeout.C:
			t.Fatal("session lookup did not queue behind the image write")
		case <-ticker.C:
		}
	}

	if err := tx.Commit().Error; err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-result:
		if err != nil {
			t.Fatalf("session lookup after image write: %v", err)
		}
	case <-timeout.C:
		t.Fatal("session lookup did not finish after the image write")
	}
}

const postgresTestEnv = "BOOTIMUS_TEST_POSTGRES_DSN"

type testStore struct {
	Storage
	db  *gorm.DB
	cfg *Config
}

func (s *testStore) postgres() bool {
	return s.cfg != nil
}

func newTestStore(t *testing.T) *testStore {
	t.Helper()
	if dsn := os.Getenv(postgresTestEnv); dsn != "" {
		return newPostgresTestStore(t, dsn)
	}
	store, err := NewSQLiteStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewSQLiteStore: %v", err)
	}
	if err := store.AutoMigrate(); err != nil {
		t.Fatalf("AutoMigrate: %v", err)
	}
	t.Cleanup(func() { store.Close() })
	return &testStore{Storage: store, db: store.db}
}

func testSchemaName(t *testing.T) string {
	t.Helper()
	b := make([]byte, 6)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return "test_" + hex.EncodeToString(b)
}

func newPostgresTestStore(t *testing.T, dsn string) *testStore {
	t.Helper()
	base, err := ParsePostgresDSN(dsn)
	if err != nil {
		t.Fatal(err)
	}
	admin, err := NewPostgresStore(base)
	if err != nil {
		t.Fatalf("connect to PostgreSQL: %v", err)
	}
	schema := testSchemaName(t)
	if err := admin.db.Exec("CREATE SCHEMA " + schema).Error; err != nil {
		t.Fatalf("create schema: %v", err)
	}
	cfg := *base
	cfg.SearchPath = schema
	store, err := NewPostgresStore(&cfg)
	if err != nil {
		t.Fatalf("connect to schema %s: %v", schema, err)
	}
	t.Cleanup(func() {
		if sqlDB, err := store.db.DB(); err == nil {
			sqlDB.Close()
		}
		admin.db.Exec("DROP SCHEMA IF EXISTS " + schema + " CASCADE")
		if sqlDB, err := admin.db.DB(); err == nil {
			sqlDB.Close()
		}
	})
	if err := store.AutoMigrate(); err != nil {
		t.Fatalf("AutoMigrate on PostgreSQL: %v", err)
	}
	return &testStore{Storage: store, db: store.db, cfg: &cfg}
}
