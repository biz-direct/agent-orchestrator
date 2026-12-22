//go:build !race

package sqlite

import "testing"

const (
	beforeAccountUsageNotifications = 20261217200322301
	accountUsageNotifications       = 20261221210000000
)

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
