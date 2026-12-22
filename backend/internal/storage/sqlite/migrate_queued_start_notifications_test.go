//go:build !race

package sqlite

import (
	"database/sql"
	"slices"
	"testing"
)

const (
	queuedStarts             = 20261222060000000
	queuedStartNotifications = 20261222070000000
)

// The rebuild that lets a failed queued start have no session keeps every
// notification of every earlier type, its indexes and unread counts, through
// up, down and up again; a rollback drops only the queued-start rows.
func TestMigrationQueuedStartNotificationsRoundTrip(t *testing.T) {
	db := openMigratedDatabaseCopy(t, queuedStarts)
	const ts = "2026-12-22T08:00:00Z"
	mustExec(t, db, `INSERT INTO projects(id,path,registered_at) VALUES ('p1','/tmp/p1',?), ('p2','/tmp/p2',?)`, ts, ts)
	mustExec(t, db, `
INSERT INTO sessions (id, num, kind, activity_last_at, created_at, updated_at)
VALUES ('s1', 1, 'worker', ?, ?, ?), ('s2', 2, 'worker', ?, ?, ?)`, ts, ts, ts, ts, ts, ts)
	mustExec(t, db, `
INSERT INTO notifications (id, session_id, project_id, pr_url, type, title, body, status, created_at, resolved_at, dismissed_at, source_key) VALUES
('n01', 's1', 'p1', '',                 'needs_input',              'Input',    'b', 'unread', ?, NULL, NULL, ''),
('n02', 's1', 'p1', 'https://x/pr/1',   'ready_to_merge',           'Ready',    'b', 'read',   ?, ?,    NULL, ''),
('n03', 's2', NULL, 'https://x/pr/2',   'pr_merged',                'Merged',   'b', 'unread', ?, NULL, ?,    ''),
('n04', 's2', 'p1', 'https://x/pr/3',   'pr_closed_unmerged',       'Closed',   'b', 'read',   ?, NULL, NULL, ''),
('n05', 's1', 'p1', 'https://x/pr/1',   'review_completed',         'Reviewed', 'b', 'unread', ?, NULL, NULL, 'review:1'),
('n06', 's2', NULL, 'https://x/pr/2',   'review_changes_requested', 'Changes',  'b', 'unread', ?, ?,    NULL, 'review:2'),
('n07', 's1', NULL, '',                 'browser_approval',         'Approval', 'b', 'unread', ?, NULL, NULL, 'browser_approval:apr_1'),
('n08', 's2', 'p1', '',                 'account_usage_exhausted',  'Used up',  'b', 'read',   ?, NULL, ?,    'account_usage:s2'),
('n09', 's1', 'p1', '',                 'usage_limit_stopped',      'Stopped',  'b', 'unread', ?, NULL, NULL, 'usage_limit:s1:1')`,
		ts, ts, ts, ts, ts, ts, ts, ts, ts, ts, ts, ts, ts)

	sessionless := func(id, typ, project, source string) error {
		_, err := db.Exec(`
INSERT INTO notifications (id, session_id, project_id, type, title, body, status, created_at, source_key)
VALUES (?, NULL, ?, ?, 'Not started', 'b', 'unread', ?, ?)`, id, project, typ, ts, source)
		return err
	}
	if sessionless("q0", "needs_input", "p1", "") == nil {
		t.Fatal("a notification with no session was accepted before the migration")
	}

	rows0, indexes0, triggers0, unread0 := notificationState(t, db)
	if len(rows0) != 9 {
		t.Fatalf("seeded %d notifications, want 9", len(rows0))
	}

	upTo(t, db, queuedStartNotifications)
	rows1, indexes1, triggers1, unread1 := notificationState(t, db)
	if !slices.Equal(rows1, rows0) {
		t.Fatalf("rows changed in the upgrade:\nbefore %v\nafter  %v", rows0, rows1)
	}
	if !slices.Equal(indexes1, indexes0) {
		t.Fatalf("indexes changed in the upgrade:\nbefore %v\nafter  %v", indexes0, indexes1)
	}
	if !slices.Equal(triggers1, triggers0) || !slices.Equal(unread1, unread0) {
		t.Fatalf("triggers %v -> %v, unread %v -> %v", triggers0, triggers1, unread0, unread1)
	}
	noForeignKeyViolations(t, db)

	if err := sessionless("q1", "queued_start_failed", "p1", "queued_start:q1:failed"); err != nil {
		t.Fatalf("a failed queued start with no session was refused: %v", err)
	}
	if sessionless("q1b", "queued_start_failed", "p1", "queued_start:q1:failed") == nil {
		t.Fatal("a second notification for the same queued start outcome was accepted")
	}
	for _, typ := range []string{"needs_input", "usage_limit_stopped", "queued_start_started"} {
		if sessionless("q-"+typ, typ, "p1", "queued_start:"+typ) == nil {
			t.Fatalf("a %s notification with no session was accepted", typ)
		}
	}
	mustExec(t, db, `
INSERT INTO notifications (id, session_id, type, title, body, status, created_at, source_key)
VALUES ('q2', 's1', 'queued_start_started', 'Started', 'b', 'unread', ?, 'queued_start:q2:started')`, ts)
	if err := sessionless("q3", "queued_start_failed", "p2", "queued_start:q3:failed"); err != nil {
		t.Fatal(err)
	}
	mustExec(t, db, `DELETE FROM projects WHERE id = 'p2'`)
	var orphaned int
	if err := db.QueryRow(`SELECT count(*) FROM notifications WHERE id = 'q3'`).Scan(&orphaned); err != nil {
		t.Fatal(err)
	}
	if orphaned != 0 {
		t.Fatal("removing a project kept its sessionless notification")
	}
	if _, _, _, unread := notificationState(t, db); slices.Equal(unread, unread0) {
		t.Fatalf("unread counts %v did not count the queued-start notifications", unread)
	}

	downTo(t, db, queuedStarts)
	rows2, indexes2, triggers2, unread2 := notificationState(t, db)
	if !slices.Equal(rows2, rows0) {
		t.Fatalf("rows after rollback:\nwant %v\ngot  %v", rows0, rows2)
	}
	if !slices.Equal(indexes2, indexes0) || !slices.Equal(triggers2, triggers0) || !slices.Equal(unread2, unread0) {
		t.Fatalf("rollback changed indexes %v, triggers %v or unread %v", indexes2, triggers2, unread2)
	}
	noForeignKeyViolations(t, db)

	upTo(t, db, queuedStartNotifications)
	rows3, indexes3, _, unread3 := notificationState(t, db)
	if !slices.Equal(rows3, rows0) || !slices.Equal(indexes3, indexes1) || !slices.Equal(unread3, unread0) {
		t.Fatalf("second upgrade: rows %v, indexes %v, unread %v", rows3, indexes3, unread3)
	}
}

// notificationState is every notification row, the table's index
// definitions and triggers, and the unread count per session.
func notificationState(t *testing.T, db *sql.DB) (rows, indexes, triggers, unread []string) {
	t.Helper()
	rows = queryStrings(t, db, `
SELECT quote(id)||'|'||quote(session_id)||'|'||quote(project_id)||'|'||quote(pr_url)||'|'||quote(type)||'|'||
       quote(title)||'|'||quote(body)||'|'||quote(status)||'|'||quote(created_at)||'|'||quote(resolved_at)||'|'||
       quote(dismissed_at)||'|'||quote(source_key)
FROM notifications ORDER BY id`)
	indexes = queryStrings(t, db, `
SELECT name||':'||coalesce(sql, '') FROM sqlite_master
WHERE type = 'index' AND tbl_name = 'notifications' AND name NOT LIKE 'sqlite_autoindex_%' ORDER BY name`)
	triggers = queryStrings(t, db, `
SELECT name FROM sqlite_master WHERE type = 'trigger' AND (tbl_name = 'notifications' OR sql LIKE '%notifications%') ORDER BY name`)
	unread = queryStrings(t, db, `
SELECT coalesce(session_id, '-')||':'||count(*) FROM notifications
WHERE status = 'unread' AND dismissed_at IS NULL GROUP BY session_id ORDER BY 1`)
	return rows, indexes, triggers, unread
}

func queryStrings(t *testing.T, db *sql.DB, query string) []string {
	t.Helper()
	rs, err := db.Query(query)
	if err != nil {
		t.Fatal(err)
	}
	defer rs.Close()
	out := []string{}
	for rs.Next() {
		var s string
		if err := rs.Scan(&s); err != nil {
			t.Fatal(err)
		}
		out = append(out, s)
	}
	if err := rs.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func noForeignKeyViolations(t *testing.T, db *sql.DB) {
	t.Helper()
	if bad := queryStrings(t, db, `SELECT "table"||':'||rowid FROM pragma_foreign_key_check('notifications')`); len(bad) != 0 {
		t.Fatalf("foreign key violations: %v", bad)
	}
}
