-- name: InsertRoutingLog :exec
INSERT INTO routing_decision_log(project_id, decision_ns, remote_session_id, decision_json, prompt)
VALUES (?, ?, ?, ?, ?)
ON CONFLICT(project_id, remote_session_id) DO NOTHING;

-- name: ListRoutingLog :many
SELECT id, decision_json, CAST(CASE WHEN sqlc.arg(include_prompt) THEN prompt ELSE '' END AS TEXT) AS prompt
FROM routing_decision_log WHERE project_id = sqlc.arg(project_id)
ORDER BY decision_ns DESC, id DESC LIMIT sqlc.arg(max_rows);

-- name: GetRoutingLog :one
SELECT id, decision_json, prompt FROM routing_decision_log WHERE project_id = ? AND id = ?;
