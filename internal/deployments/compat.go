package deployments

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/orbit-platform/orbit/internal/authz"
)

type LogEntry = LogLine

type ErrInvalidTransition struct {
	From, To Status
}

func (e *ErrInvalidTransition) Error() string {
	return fmt.Sprintf("illegal deployment transition %s -> %s", e.From, e.To)
}

func nonNilJSON(b []byte) []byte {
	if len(b) == 0 {
		return []byte("{}")
	}
	return b
}

func insertEvent(ctx context.Context, tx pgx.Tx, depID uuid.UUID, eventType, message string, metadata map[string]any) error {
	if metadata == nil {
		metadata = map[string]any{}
	}
	raw, err := json.Marshal(metadata)
	if err != nil {
		return err
	}
	if len(message) > 2000 {
		message = message[:2000]
	}
	_, err = tx.Exec(ctx, `INSERT INTO deployment_events (deployment_id, event_type, message, metadata) VALUES ($1, $2, $3, $4)`,
		depID, eventType, message, raw)
	return err
}

func appendEvent(ctx context.Context, tx pgx.Tx, depID uuid.UUID, eventType, message string, metadata map[string]any) error {
	return insertEvent(ctx, tx, depID, eventType, message, metadata)
}

func enqueueOutbox(ctx context.Context, tx pgx.Tx, aggregateID uuid.UUID, eventType, subject string, payload any, correlationID string) error {
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	headers := map[string]string{}
	if correlationID != "" {
		headers["correlation_id"] = correlationID
	}
	hraw, _ := json.Marshal(headers)
	_, err = tx.Exec(ctx, `INSERT INTO outbox_events (id, aggregate_type, aggregate_id, event_type, subject, payload, headers)
		VALUES ($1, 'deployment', $2, $3, $4, $5, $6)`, uuid.New(), aggregateID, eventType, subject, body, hraw)
	return err
}

func (s *Service) loadForUser(ctx context.Context, depID, userID uuid.UUID) (*Deployment, error) {
	orgID, err := s.deploymentOrg(ctx, s.pool, depID)
	if err != nil {
		return nil, err
	}
	if _, err := s.orgs.Authorize(ctx, orgID, userID, authz.DeploymentsRead); err != nil {
		return nil, err
	}
	d, err := s.GetRecord(ctx, depID)
	if err != nil {
		return nil, err
	}
	return &d, nil
}

func (s *Service) GetForUser(ctx context.Context, depID, actorID uuid.UUID) (*Deployment, error) {
	return s.loadForUser(ctx, depID, actorID)
}
