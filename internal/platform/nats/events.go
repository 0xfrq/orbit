package nats

import (
	"encoding/json"
	"fmt"
	"time"
)

// Versioned event subjects. Domain events flow through the durable outbox into
// the ORBIT_EVENTS stream; consumers filter these subjects.
const (
	SubjectDeploymentRequested = "orbit.deployments.requested"
	SubjectDeploymentCancelled = "orbit.deployments.cancelled"
	SubjectDeploymentCompleted = "orbit.deployments.completed"
	SubjectDeploymentFailed    = "orbit.deployments.failed"
	SubjectRuntimeUpdated      = "orbit.runtime.updated"
	SubjectBuildRequested      = "orbit.builds.requested"
	SubjectBuildCompleted      = "orbit.builds.completed"
	SubjectBuildFailed         = "orbit.builds.failed"
)

// EventVersion is the envelope schema version. Bump on breaking payload changes
// and keep consumers tolerant of unknown fields.
const EventVersion = 1

// Envelope is the versioned wrapper for every Orbit domain event on JetStream.
type Envelope struct {
	EventID       string          `json:"event_id"`
	EventType     string          `json:"event_type"`
	EventVersion  int             `json:"event_version"`
	AggregateID   string          `json:"aggregate_id"`
	OccurredAt    time.Time       `json:"occurred_at"`
	CorrelationID string          `json:"correlation_id"`
	Payload       json.RawMessage `json:"payload"`
}

// Validate checks the minimum fields consumers rely on.
func (e Envelope) Validate() error {
	if e.EventID == "" || e.EventType == "" || e.AggregateID == "" {
		return fmt.Errorf("event envelope requires event_id, event_type and aggregate_id")
	}
	if e.EventVersion < 1 {
		return fmt.Errorf("event envelope requires event_version >= 1")
	}
	if len(e.Payload) == 0 || !json.Valid(e.Payload) {
		return fmt.Errorf("event payload must be valid JSON")
	}
	return nil
}

// DeploymentEventPayload is the payload for deployment lifecycle events.
// Consumers always re-read authoritative state from PostgreSQL by DeploymentID;
// the payload is a hint, never the source of truth.
type DeploymentEventPayload struct {
	DeploymentID  string `json:"deployment_id"`
	ApplicationID string `json:"application_id"`
	EnvironmentID string `json:"environment_id"`
	Kind          string `json:"kind"`
	ReleaseNumber int64  `json:"release_number"`
	Status        string `json:"status,omitempty"`
	Reason        string `json:"reason,omitempty"`
}
