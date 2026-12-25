package projects

import (
	"log/slog"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/orbit-platform/orbit/internal/identity"
	"github.com/orbit-platform/orbit/internal/platform/apperr"
	"github.com/orbit-platform/orbit/internal/platform/httpx"
)

// Handler exposes project and environment endpoints behind RequireAuth.
type Handler struct {
	svc    *Service
	logger *slog.Logger
}

func NewHandler(svc *Service, logger *slog.Logger) *Handler {
	return &Handler{svc: svc, logger: logger}
}

func (h *Handler) Mount(r chi.Router) {
	r.Route("/projects", func(r chi.Router) {
		r.Get("/", h.list)
		r.Post("/", h.create)
		r.Get("/{projectID}", h.get)
		r.Patch("/{projectID}", h.update)
		r.Delete("/{projectID}", h.remove)
		r.Get("/{projectID}/environments", h.listEnvironments)
		r.Post("/{projectID}/environments", h.createEnvironment)
	})
}

func (h *Handler) list(w http.ResponseWriter, r *http.Request) {
	actor := identity.MustUser(r.Context()).ID
	q := r.URL.Query()
	var orgID *uuid.UUID
	if raw := q.Get("organization_id"); raw != "" {
		id, err := uuid.Parse(raw)
		if err != nil {
			httpx.Error(w, r, apperr.Invalid("organization_id", "must be a UUID"))
			return
		}
		orgID = &id
	}
	p, err := httpx.ParsePageParams(r)
	if err != nil {
		httpx.Error(w, r, apperr.Invalid("limit", err.Error()))
		return
	}
	var cur *Cursor
	if p.Cursor != nil {
		cur = &Cursor{CreatedAt: p.Cursor.CreatedAt, ID: p.Cursor.ID}
	}
	rows, err := h.svc.List(r.Context(), actor, orgID, p.Limit, cur)
	if err != nil {
		httpx.Error(w, r, err)
		return
	}
	resp := httpx.NewListResponse(rows, p.Limit, func(pr Project) (time.Time, uuid.UUID) { return pr.CreatedAt, pr.ID })
	httpx.JSON(w, http.StatusOK, resp)
}

type createProjectRequest struct {
	OrganizationID string `json:"organization_id" validate:"required,uuid"`
	Name           string `json:"name" validate:"required,min=1,max=80"`
	Description    string `json:"description" validate:"max=500"`
}

func (h *Handler) create(w http.ResponseWriter, r *http.Request) {
	var req createProjectRequest
	if err := httpx.DecodeJSON(r, &req); err != nil {
		httpx.Error(w, r, err)
		return
	}
	if err := httpx.Validate(req); err != nil {
		httpx.Error(w, r, err)
		return
	}
	orgID, _ := uuid.Parse(req.OrganizationID)
	detail, err := h.svc.Create(r.Context(), orgID, identity.MustUser(r.Context()).ID, req.Name, req.Description)
	if err != nil {
		httpx.Error(w, r, err)
		return
	}
	httpx.JSON(w, http.StatusCreated, detail)
}

func (h *Handler) get(w http.ResponseWriter, r *http.Request) {
	id, err := httpx.PathUUID(r, "projectID", "project")
	if err != nil {
		httpx.Error(w, r, err)
		return
	}
	detail, err := h.svc.Get(r.Context(), id, identity.MustUser(r.Context()).ID)
	if err != nil {
		httpx.Error(w, r, err)
		return
	}
	httpx.JSON(w, http.StatusOK, detail)
}

type updateProjectRequest struct {
	Name        *string `json:"name" validate:"omitempty,min=1,max=80"`
	Description *string `json:"description" validate:"omitempty,max=500"`
}

func (h *Handler) update(w http.ResponseWriter, r *http.Request) {
	id, err := httpx.PathUUID(r, "projectID", "project")
	if err != nil {
		httpx.Error(w, r, err)
		return
	}
	var req updateProjectRequest
	if err := httpx.DecodeJSON(r, &req); err != nil {
		httpx.Error(w, r, err)
		return
	}
	if err := httpx.Validate(req); err != nil {
		httpx.Error(w, r, err)
		return
	}
	p, err := h.svc.Update(r.Context(), id, identity.MustUser(r.Context()).ID, req.Name, req.Description)
	if err != nil {
		httpx.Error(w, r, err)
		return
	}
	httpx.JSON(w, http.StatusOK, p)
}

func (h *Handler) remove(w http.ResponseWriter, r *http.Request) {
	id, err := httpx.PathUUID(r, "projectID", "project")
	if err != nil {
		httpx.Error(w, r, err)
		return
	}
	if err := h.svc.Delete(r.Context(), id, identity.MustUser(r.Context()).ID); err != nil {
		httpx.Error(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) listEnvironments(w http.ResponseWriter, r *http.Request) {
	id, err := httpx.PathUUID(r, "projectID", "project")
	if err != nil {
		httpx.Error(w, r, err)
		return
	}
	detail, err := h.svc.Get(r.Context(), id, identity.MustUser(r.Context()).ID)
	if err != nil {
		httpx.Error(w, r, err)
		return
	}
	httpx.JSON(w, http.StatusOK, map[string]any{"items": detail.Environments})
}

type createEnvironmentRequest struct {
	Name string `json:"name" validate:"required,min=1,max=100"`
	Slug string `json:"slug" validate:"omitempty,max=30"`
}

func (h *Handler) createEnvironment(w http.ResponseWriter, r *http.Request) {
	id, err := httpx.PathUUID(r, "projectID", "project")
	if err != nil {
		httpx.Error(w, r, err)
		return
	}
	var req createEnvironmentRequest
	if err := httpx.DecodeJSON(r, &req); err != nil {
		httpx.Error(w, r, err)
		return
	}
	if err := httpx.Validate(req); err != nil {
		httpx.Error(w, r, err)
		return
	}
	env, err := h.svc.CreateEnvironment(r.Context(), id, identity.MustUser(r.Context()).ID, req.Name, req.Slug)
	if err != nil {
		httpx.Error(w, r, err)
		return
	}
	httpx.JSON(w, http.StatusCreated, env)
}
