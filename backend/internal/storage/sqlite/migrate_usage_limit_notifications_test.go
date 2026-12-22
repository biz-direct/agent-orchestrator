//go:build !race

package sqlite

import "testing"

// limitWaits is the migration before the usage-limit notifications.
const (
	limitWaits              = 20261222040000000
	usageLimitNotifications = 20261222050000000
)

// The upgrade keeps every notification, the account-usage ones included, and
// accepts the new type; a rollback drops only rows of the new type.
func TestMigrationUsageLimitNotificationsRoundTrip(t *testing.T) {
	db := openMigratedDatabaseCopy(t, limitWaits)
	const timestamp = "2026-12-21T08:00:00Z"
	if _, err := db.Exec(`
INSERT INTO sessions (id, num, kind, activity_last_at, created_at, updated_at)
VALUES ('standalone-1', 1, 'worker', ?, ?, ?);
INSERT INTO notifications (id, session_id, type, title, body, status, created_at, source_key)
VALUES ('approval-1', 'standalone-1', 'browser_approval', 'Approval', 'Body', 'unread', ?, 'browser_approval:apr_1');
INSERT INTO notifications (id, session_id, type, title, body, status, created_at, source_key)
VALUES ('usage-1', 'standalone-1', 'account_usage_exhausted', 'Used up', 'Body', 'unread', ?, 'account_usage:standalone-1');`,
		timestamp, timestamp, timestamp, timestamp, timestamp); err != nil {
		t.Fatal(err)
	}
	insertStopped := func() error {
		_, err := db.Exec(`
INSERT INTO notifications (id, session_id, type, title, body, status, created_at, source_key)
VALUES ('stopped-1', 'standalone-1', 'usage_limit_stopped', 'Stopped', 'Body', 'unread', ?, 'usage_limit:standalone-1:1')`, timestamp)
		return err
	}
	if insertStopped() == nil {
		t.Fatal("usage_limit_stopped was accepted before the migration")
	}

	upTo(t, db, usageLimitNotifications)
	if err := insertStopped(); err != nil {
		t.Fatalf("insert usage_limit_stopped after migration: %v", err)
	}
	var carried int
	if err := db.QueryRow(`SELECT count(*) FROM notifications WHERE id IN ('approval-1', 'usage-1') AND status = 'unread'`).Scan(&carried); err != nil {
		t.Fatal(err)
	}
	if carried != 2 {
		t.Fatal("a notification was lost in the upgrade")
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

	downTo(t, db, limitWaits)
	var stopped, kept int
	if err := db.QueryRow(`SELECT count(*) FROM notifications WHERE type = 'usage_limit_stopped'`).Scan(&stopped); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(`SELECT count(*) FROM notifications WHERE id IN ('approval-1', 'usage-1')`).Scan(&kept); err != nil {
		t.Fatal(err)
	}
	if stopped != 0 || kept != 2 {
		t.Fatalf("after rollback stopped=%d kept=%d", stopped, kept)
	}
}
