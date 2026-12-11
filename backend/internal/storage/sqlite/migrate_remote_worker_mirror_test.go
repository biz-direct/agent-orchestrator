//go:build !race

package sqlite

import (
	"testing"
)

// Before host projects carried the host's name, two hosts that cloned the same
// repository could each record a worker app-1. The mirror migration must not
// fail on them, and the same id on another host must still be recorded.
func TestRemoteWorkerMirrorMigrationKeepsSharedSessionIDs(t *testing.T) {
	const workerHosts int64 = 20261210195822798
	const mirror int64 = 20261210201154555
	db := openMigratedDatabaseCopy(t, workerHosts)
	for _, host := range []string{"vm1", "vm2", "vm3"} {
		mustExec(t, db, `INSERT INTO worker_hosts(name,url,host_id,added_at) VALUES (?,?,?,CURRENT_TIMESTAMP)`, host, "http://"+host, "h_"+host)
	}
	insert := `INSERT INTO worker_host_sessions(host_name,session_id,remote_project_id,local_project_id,created_at)
		VALUES (?,'app-1','app','app',CURRENT_TIMESTAMP) ON CONFLICT (host_name, session_id) DO NOTHING`
	mustExec(t, db, insert, "vm1")
	mustExec(t, db, insert, "vm2")

	upTo(t, db, mirror)
	mustExec(t, db, insert, "vm3")
	mustExec(t, db, insert, "vm3")
	var rows int
	if err := db.QueryRow(`SELECT COUNT(*) FROM worker_host_sessions WHERE session_id='app-1' AND gone=0 AND snapshot=''`).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if rows != 3 {
		t.Fatalf("every host keeps its own app-1 after the migration: %d rows", rows)
	}
}
