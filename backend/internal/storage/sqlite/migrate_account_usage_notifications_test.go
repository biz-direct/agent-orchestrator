//go:build !race

package sqlite

import (
	"context"
	"database/sql"
	"io/fs"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/pressly/goose/v3"
)

// beforeAccountUsageNotifications is the last migration v0.3.15 shipped: the
// test upgrades a synthetic database at that version.
const (
	beforeAccountUsageNotifications = 20261217200322301
	accountUsageNotifications       = 20261221210000000
)

// An upgrade from v0.3.15 keeps every notification and accepts the new type;
// a rollback drops only rows of the new type.
func TestMigrationAccountUsageNotificationsRoundTrip(t *testing.T) {
	db := openMigratedDatabaseCopy(t, beforeAccountUsageNotifications)
	const timestamp = "2026-12-21T08:00:00Z"
	if _, err := db.Exec(`
INSERT INTO sessions (id, num, kind, activity_last_at, created_at, updated_at)
VALUES ('standalone-1', 1, 'worker', ?, ?, ?);
INSERT INTO notifications (id, session_id, type, title, body, status, created_at, source_key)
VALUES ('approval-1', 'standalone-1', 'browser_approval', 'Approval', 'Body', 'unread', ?, 'browser_approval:apr_1');`,
		timestamp, timestamp, timestamp, timestamp); err != nil {
		t.Fatal(err)
	}
	insertUsedUp := func() error {
		_, err := db.Exec(`
INSERT INTO notifications (id, session_id, type, title, body, status, created_at, source_key)
VALUES ('usage-1', 'standalone-1', 'account_usage_exhausted', 'Used up', 'Body', 'unread', ?, 'account_usage:standalone-1')`, timestamp)
		return err
	}
	if insertUsedUp() == nil {
		t.Fatal("account_usage_exhausted was accepted before the migration")
	}

	upTo(t, db, accountUsageNotifications)
	if err := insertUsedUp(); err != nil {
		t.Fatalf("insert account_usage_exhausted after migration: %v", err)
	}
	var carried int
	if err := db.QueryRow(`SELECT count(*) FROM notifications WHERE id = 'approval-1' AND type = 'browser_approval' AND status = 'unread' AND source_key = 'browser_approval:apr_1'`).Scan(&carried); err != nil {
		t.Fatal(err)
	}
	if carried != 1 {
		t.Fatal("a notification from v0.3.15 was lost in the upgrade")
	}
	for _, index := range []string{
		"idx_notifications_status_history", "idx_notifications_history", "idx_notifications_unresolved",
		"idx_notifications_live_history", "idx_notifications_open_dedupe", "idx_notifications_source_dedupe",
		"idx_notifications_session", "idx_notifications_project", "idx_notifications_pr_url",
	} {
		var n int
		if err := db.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type = 'index' AND name = ?`, index).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != 1 {
			t.Fatalf("index %s missing after migration", index)
		}
	}

	downTo(t, db, beforeAccountUsageNotifications)
	var usedUp, kept int
	if err := db.QueryRow(`SELECT count(*) FROM notifications WHERE type = 'account_usage_exhausted'`).Scan(&usedUp); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(`SELECT count(*) FROM notifications WHERE id = 'approval-1' AND source_key = 'browser_approval:apr_1'`).Scan(&kept); err != nil {
		t.Fatal(err)
	}
	if usedUp != 0 || kept != 1 {
		t.Fatalf("after rollback usedUp=%d kept=%d", usedUp, kept)
	}
}

// syncD850AddedMigrations are the migrations sync d850408e59e0 brought in; a
// v0.3.20 database has applied every other embedded migration and none of these.
var syncD850AddedMigrations = map[int64]bool{
	20261107222615402: true,
	20261202090404360: true,
	20261209221500000: true,
	20261210073958715: true,
	20261210221132980: true,
	20261213094616272: true,
	20261213124755171: true,
	20261213153049918: true,
	20261213211941578: true,
	20261213213340892: true,
	20261214200000000: true,
	20261214200100000: true,
	20261214200200000: true,
	20261214200300000: true,
	20261214200400000: true,
	20261214200500000: true,
	20261214200600000: true,
	20261215065337461: true,
	20261215102110633: true,
	20261215114559574: true,
	20261215125113438: true,
	20261216132855659: true,
	20261216135312664: true,
	20261217141834809: true,
	20261217160000000: true,
	20261217205044000: true,
	20261219043000000: true,
	20261219163000000: true,
	20261219170000000: true,
	20261219190000000: true,
	20261219200000000: true,
	20261219210000000: true,
	20261220092013000: true,
	20261220140754261: true,
	20261220211156101: true,
	20261220215437495: true,
	20261221090000000: true,
	20261221150535087: true,
	20261222063955221: true,
	20261222090000782: true,
	20261223095155257: true,
	20261223150657288: true,
	20261223170000000: true,
}

// openForkV0320Database is a database as v0.3.20 of the fork left it.
func openForkV0320Database(t *testing.T) *sql.DB {
	t.Helper()
	sub, err := fs.Sub(migrationsFS, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	entries, err := fs.ReadDir(sub, ".")
	if err != nil {
		t.Fatal(err)
	}
	shipped := fstest.MapFS{}
	for _, entry := range entries {
		if !strings.HasSuffix(entry.Name(), ".sql") {
			continue
		}
		version, err := goose.NumericComponent(entry.Name())
		if err != nil {
			t.Fatal(err)
		}
		if syncD850AddedMigrations[version] {
			continue
		}
		data, err := fs.ReadFile(sub, entry.Name())
		if err != nil {
			t.Fatal(err)
		}
		shipped[entry.Name()] = &fstest.MapFile{Data: data}
	}
	db, err := sql.Open("sqlite", databaseURI(t.TempDir())+pragmas)
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = db.Close() })
	provider, err := goose.NewProvider(goose.DialectSQLite3, db, shipped, goose.WithLogger(goose.NopLogger()))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provider.Up(context.Background()); err != nil {
		t.Fatalf("migrate to v0.3.20: %v", err)
	}
	return db
}

// Fork decision 8: upgrading a v0.3.20 database runs upstream's notification
// rebuilds out of order. Every fork-type and session-less notification
// survives, browser approvals go, and both vocabularies are accepted after.
func TestUpgradeFromForkV0320KeepsForkNotifications(t *testing.T) {
	db := openForkV0320Database(t)
	const timestamp = "2026-12-23T08:00:00Z"
	if _, err := db.Exec(`
INSERT INTO sessions (id, num, kind, activity_last_at, created_at, updated_at)
VALUES ('worker-1', 1, 'worker', ?, ?, ?);
INSERT INTO notifications (id, session_id, type, title, body, status, created_at, source_key) VALUES
	('usage-1', 'worker-1', 'account_usage_exhausted', 'Used up', 'Body', 'unread', ?, 'account_usage:worker-1'),
	('limit-1', 'worker-1', 'usage_limit_stopped', 'Stopped', 'Body', 'unread', ?, 'usage_limit:worker-1:1'),
	('queued-1', 'worker-1', 'queued_start_started', 'Started', 'Body', 'read', ?, 'queued_start:q1:started'),
	('queued-2', NULL, 'queued_start_failed', 'Failed', 'Body', 'unread', ?, 'queued_start:q2:failed'),
	('approval-1', 'worker-1', 'browser_approval', 'Approval', 'Body', 'unread', ?, 'browser_approval:apr_1');`,
		timestamp, timestamp, timestamp, timestamp, timestamp, timestamp, timestamp, timestamp); err != nil {
		t.Fatal(err)
	}

	if err := migrate(db); err != nil {
		t.Fatalf("upgrade from v0.3.20: %v", err)
	}

	for _, id := range []string{"usage-1", "limit-1", "queued-1", "queued-2"} {
		var n int
		if err := db.QueryRow(`SELECT count(*) FROM notifications WHERE id = ?`, id).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != 1 {
			t.Fatalf("notification %s was lost in the upgrade", id)
		}
	}
	var sessionless sql.NullString
	if err := db.QueryRow(`SELECT session_id FROM notifications WHERE id = 'queued-2'`).Scan(&sessionless); err != nil {
		t.Fatal(err)
	}
	if sessionless.Valid {
		t.Fatalf("queued-2 session = %q, want none", sessionless.String)
	}
	var approvals int
	if err := db.QueryRow(`SELECT count(*) FROM notifications WHERE type = 'browser_approval'`).Scan(&approvals); err != nil {
		t.Fatal(err)
	}
	if approvals != 0 {
		t.Fatalf("browser approvals = %d after the upgrade, want 0", approvals)
	}
	for _, kind := range []string{"orchestrator_message", "turn_finished", "account_usage_exhausted", "queued_start_failed"} {
		if _, err := db.Exec(`INSERT INTO notifications (id, session_id, type, title, created_at, source_key) VALUES (?, 'worker-1', ?, 'New', ?, ?)`,
			"new-"+kind, kind, timestamp, "new:"+kind); err != nil {
			t.Fatalf("insert %s after the upgrade: %v", kind, err)
		}
	}
	if _, err := db.Exec(`INSERT INTO notifications (id, session_id, type, title, created_at) VALUES ('orphan', NULL, 'needs_input', 'No session', ?)`, timestamp); err == nil {
		t.Fatal("a needs_input notification without a session was accepted")
	}
	if _, err := db.Exec(`INSERT INTO notifications (id, session_id, type, title, created_at) VALUES ('gone', 'worker-1', 'browser_approval', 'Retired', ?)`, timestamp); err == nil {
		t.Fatal("a browser_approval notification was accepted after the upgrade")
	}
}
