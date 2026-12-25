// Package audit records security-relevant actions. Audit metadata must never
// contain credentials, tokens, secret plaintext or private key material;
// callers only pass identifiers and non-sensitive labels.
package audit

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Execer is satisfied by *pgxpool.Pool and pgx.Tx so audit rows can join the
// surrounding business transaction.
type Execer interface {
	Exec(ctx context.Context, sql string, arguments ...any) (pgconn.CommandTag, error)
}

// Entry is one audit record. OrganizationID is required for tenant scoping.
type Entry struct {
	OrganizationID uuid.UUID
	ActorID        *uuid.UUID
	Action         string
	ResourceType   string
	ResourceID     *uuid.UUID
	Metadata       map[string]any
}

// Record inserts an audit row using db (pool or transaction).
func Record(ctx context.Context, db Execer, e Entry) error {
	if e.OrganizationID == uuid.Nil || e.Action == "" || e.ResourceType == "" {
		return fmt.Errorf("audit: organization, action and resource type are required")
	}
	meta := e.Metadata
	if meta == nil {
		meta = map[string]any{}
	}
	raw, err := json.Marshal(meta)
	if err != nil {
		return fmt.Errorf("audit: marshal metadata: %w", err)
	}
	_, err = db.Exec(ctx, `INSERT INTO audit_logs (organization_id, actor_id, action, resource_type, resource_id, metadata)
		VALUES ($1, $2, $3, $4, $5, $6)`, e.OrganizationID, e.ActorID, e.Action, e.ResourceType, e.ResourceID, raw)
	if err != nil {
		return fmt.Errorf("audit: insert: %w", err)
	}
	return nil
}

// Log records a best-effort audit entry after a successful state change and
// logs a structured error if the insert fails. It must not be used as the only
// durable record of a security decision that gates access.
func Log(ctx context.Context, db Execer, logger *slog.Logger, e Entry) {
	if err := Record(ctx, db, e); err != nil {
		logger.ErrorContext(ctx, "audit record failed", "action", e.Action, "resource_type", e.ResourceType, "error", err)
	}
}

// LogRow is an audit log entry returned by List.
type LogRow struct {
	ID             uuid.UUID       `json:"id"`
	OrganizationID uuid.UUID       `json:"organization_id"`
	ActorID        *uuid.UUID      `json:"actor_id"`
	Action         string          `json:"action"`
	ResourceType   string          `json:"resource_type"`
	ResourceID     *uuid.UUID      `json:"resource_id"`
	Metadata       json.RawMessage `json:"metadata"`
	CreatedAt      time.Time       `json:"created_at"`
}

// List returns audit rows for an organization newest-first with keyset
// pagination. before is the (created_at, id) cursor; nil starts at the newest.
func List(ctx context.Context, pool *pgxpool.Pool, orgID uuid.UUID, limit int, before *Cursor) ([]LogRow, error) {
	if limit < 1 || limit > 100 {
		limit = 20
	}
	q := `SELECT id, organization_id, actor_id, action, resource_type, resource_id, metadata, created_at
		FROM audit_logs WHERE organization_id = $1`
	args := []any{orgID}
	if before != nil {
		q += ` AND (created_at, id) < ($2, $3)`
		args = append(args, before.CreatedAt, before.ID)
	}
	q += ` ORDER BY created_at DESC, id DESC LIMIT $` + fmt.Sprint(len(args)+1)
	args = append(args, limit+1)
	rows, err := pool.Query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]LogRow, 0, limit+1)
	for rows.Next() {
		var r LogRow
		if err := rows.Scan(&r.ID, &r.OrganizationID, &r.ActorID, &r.Action, &r.ResourceType, &r.ResourceID, &r.Metadata, &r.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// Cursor is a keyset position for audit listing.
type Cursor struct {
	CreatedAt time.Time
	ID        uuid.UUID
}

// ScanOne is a helper for consumers that need a single audit row.
func ScanOne(row pgx.Row) (LogRow, error) {
	var r LogRow
	err := row.Scan(&r.ID, &r.OrganizationID, &r.ActorID, &r.Action, &r.ResourceType, &r.ResourceID, &r.Metadata, &r.CreatedAt)
	return r, err
}
