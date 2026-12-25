package httpx

import (
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/orbit-platform/orbit/internal/platform/apperr"
)

// PathUUID parses a chi URL parameter as a UUID. Malformed identifiers are
// reported as NOT_FOUND for resource rather than leaking parsing details.
func PathUUID(r *http.Request, name, resource string) (uuid.UUID, error) {
	raw := chi.URLParam(r, name)
	id, err := uuid.Parse(raw)
	if err != nil || id == uuid.Nil {
		return uuid.Nil, apperr.NotFound(resource)
	}
	return id, nil
}
