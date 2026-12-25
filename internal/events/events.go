// Package events defines durable outbox enqueueing and the shared payloads for
// deployment lifecycle events. Outbox rows are written in the same PostgreSQL
// transaction as the state change they describe.
package events

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/google/uuid"

	"github.com/orbit-platform/orbit/internal/platform/database"
)

const (
	TypeDeploymentRequested = "deployment.requested"
	TypeDeploymentCancelled = "deployment.cancelled"
	TypeDeploymentCompleted = "deployment.completed"
	TypeDeploymentFailed    = "deployment.failed"
	TypeRuntimeUpdated      = "runtime.updated"
)

var subjects = map[string]string{
	TypeDeploymentRequested: "orbit.deployments.requested",
	TypeDeploymentCancelled: "orbit.deployments.cancelled",
	TypeDeploymentCompleted: "orbit.deployments.completed",
	TypeDeploymentFailed:    "orbit.deployments.failed",
	TypeRuntimeUpdated:      "orbit.runtime.updated",
}

// Subject returns the JetStream subject for an outbox event type.
func Subject(eventType string) (string, error) {
	s, ok := subjects[eventType]
	if !ok {
		return "", fmt.Errorf("unknown outbox event type %q", eventType)
	}
	return s, nil
}

// DeploymentPayload is the JSON payload for deployment lifecycle events.
// Consumers treat it as a hint and load authoritative state from PostgreSQL.
type DeploymentPayload struct {
	DeploymentID  string `json:"deployment_id"`
	ApplicationID string `json:"application_id"`
	EnvironmentID string `json:"environment_id"`
	Kind          string `json:"kind"`
	ReleaseNumber int64  `json:"release_number"`
	Status        string `json:"status,omitempty"`
	Reason        string `json:"reason,omitempty"`
}

// Enqueue inserts an outbox event using db (transaction or pool). The
// background outbox publisher later delivers it to JetStream and marks it
// published; delivery is at-least-once.
func Enqueue(ctx context.Context, db database.DBTX, aggregateType string, aggregateID uuid.UUID, eventType string, payload any) (uuid.UUID, error) {
	subject, err := Subject(eventType)
	if err != nil {
		return uuid.Nil, err
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return uuid.Nil, errors.New("marshal outbox payload")
	}
	id := uuid.New()
	_, err = db.Exec(ctx, `INSERT INTO outbox_events (id, aggregate_type, aggregate_id, event_type, subject, payload)
		VALUES ($1, $2, $3, $4, $5, $6)`, id, aggregateType, aggregateID, eventType, subject, raw)
	if err != nil {
		return uuid.Nil, err
	}
	return id, nil
}
