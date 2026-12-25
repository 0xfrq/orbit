package applications

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/orbit-platform/orbit/internal/identity"
	"github.com/orbit-platform/orbit/internal/platform/apperr"
	"github.com/orbit-platform/orbit/internal/platform/httpx"
)

type Handler struct {
	svc    *Service
	logger *slog.Logger
}

func NewHandler(svc *Service, logger *slog.Logger) *Handler {
	return &Handler{svc: svc, logger: logger}
}

func (h *Handler) Mount(r chi.Router) {
	r.Route("/organizations/{organizationID}/repositories", func(r chi.Router) {
		r.Post("/", h.createRepository)
		r.Get("/", h.listRepositories)
	})
	r.Delete("/repositories/{repositoryID}", h.deleteRepository)
	r.Post("/projects/{projectID}/applications", h.create)
	r.Get("/projects/{projectID}/applications", h.list)
	r.Get("/applications/{applicationID}", h.get)
	r.Patch("/applications/{applicationID}", h.update)
	r.Delete("/applications/{applicationID}", h.remove)
}

type createRepositoryRequest struct {
	Repository     string `json:"repository" validate:"required,max=200"`
	DefaultBranch  string `json:"default_branch" validate:"omitempty,max=120"`
	InstallationID string `json:"installation_id" validate:"omitempty,max=100"`
	AccessToken    string `json:"access_token" validate:"omitempty,max=512"`
}

func (h *Handler) createRepository(w http.ResponseWriter, r *http.Request) {
	orgID, err := httpx.PathUUID(r, "organizationID", "organization")
	if err != nil {
		httpx.Error(w, r, err)
		return
	}
	var req createRepositoryRequest
	if err := httpx.DecodeJSON(r, &req); err != nil {
		httpx.Error(w, r, err)
		return
	}
	if err := httpx.Validate(req); err != nil {
		httpx.Error(w, r, err)
		return
	}
	repo, err := h.svc.CreateRepository(r.Context(), orgID, identity.MustUser(r.Context()).ID, req.Repository, req.DefaultBranch, req.InstallationID, req.AccessToken)
	if err != nil {
		httpx.Error(w, r, err)
		return
	}
	httpx.JSON(w, http.StatusCreated, repo)
}

func (h *Handler) listRepositories(w http.ResponseWriter, r *http.Request) {
	orgID, err := httpx.PathUUID(r, "organizationID", "organization")
	if err != nil {
		httpx.Error(w, r, err)
		return
	}
	repos, err := h.svc.ListRepositories(r.Context(), orgID, identity.MustUser(r.Context()).ID)
	if err != nil {
		httpx.Error(w, r, err)
		return
	}
	httpx.JSON(w, http.StatusOK, map[string]any{"items": repos})
}

func (h *Handler) deleteRepository(w http.ResponseWriter, r *http.Request) {
	repoID, err := httpx.PathUUID(r, "repositoryID", "repository")
	if err != nil {
		httpx.Error(w, r, err)
		return
	}
	if err := h.svc.DeleteRepository(r.Context(), repoID, identity.MustUser(r.Context()).ID); err != nil {
		httpx.Error(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

type createApplicationRequest struct {
	Name                 string         `json:"name" validate:"required,min=1,max=100"`
	RepositoryID         *string        `json:"repository_id" validate:"omitempty,uuid"`
	DefaultBranch        string         `json:"default_branch" validate:"omitempty,max=120"`
	BuildConfiguration   *BuildConfig   `json:"build_configuration"`
	RuntimeConfiguration *RuntimeConfig `json:"runtime_configuration"`
}

func (h *Handler) create(w http.ResponseWriter, r *http.Request) {
	projectID, err := httpx.PathUUID(r, "projectID", "project")
	if err != nil {
		httpx.Error(w, r, err)
		return
	}
	var req createApplicationRequest
	if err := httpx.DecodeJSON(r, &req); err != nil {
		httpx.Error(w, r, err)
		return
	}
	if err := httpx.Validate(req); err != nil {
		httpx.Error(w, r, err)
		return
	}
	in := CreateInput{Name: req.Name, DefaultBranch: req.DefaultBranch, Build: req.BuildConfiguration, Runtime: req.RuntimeConfiguration}
	if req.RepositoryID != nil {
		id, err := uuid.Parse(*req.RepositoryID)
		if err != nil {
			httpx.Error(w, r, apperr.Invalid("repository_id", "must be a UUID"))
			return
		}
		in.RepositoryID = &id
	}
	app, err := h.svc.Create(r.Context(), projectID, identity.MustUser(r.Context()).ID, in)
	if err != nil {
		httpx.Error(w, r, err)
		return
	}
	httpx.JSON(w, http.StatusCreated, app)
}

func (h *Handler) list(w http.ResponseWriter, r *http.Request) {
	projectID, err := httpx.PathUUID(r, "projectID", "project")
	if err != nil {
		httpx.Error(w, r, err)
		return
	}
	apps, err := h.svc.List(r.Context(), projectID, identity.MustUser(r.Context()).ID)
	if err != nil {
		httpx.Error(w, r, err)
		return
	}
	httpx.JSON(w, http.StatusOK, map[string]any{"items": apps})
}

func (h *Handler) get(w http.ResponseWriter, r *http.Request) {
	appID, err := httpx.PathUUID(r, "applicationID", "application")
	if err != nil {
		httpx.Error(w, r, err)
		return
	}
	app, err := h.svc.Get(r.Context(), appID, identity.MustUser(r.Context()).ID)
	if err != nil {
		httpx.Error(w, r, err)
		return
	}
	httpx.JSON(w, http.StatusOK, app)
}

// NullableUUID records whether a JSON field was present and its nullable UUID
// value, so PATCH can distinguish "absent" from "explicit null".
type NullableUUID struct {
	Set   bool
	Value *uuid.UUID
}

func (n *NullableUUID) UnmarshalJSON(b []byte) error {
	n.Set = true
	if string(b) == "null" {
		n.Value = nil
		return nil
	}
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		return err
	}
	id, err := uuid.Parse(s)
	if err != nil {
		return err
	}
	n.Value = &id
	return nil
}

type updateApplicationRequest struct {
	Name                 *string        `json:"name" validate:"omitempty,min=1,max=100"`
	RepositoryID         NullableUUID   `json:"repository_id"`
	DefaultBranch        *string        `json:"default_branch" validate:"omitempty,max=120"`
	BuildConfiguration   *BuildConfig   `json:"build_configuration"`
	RuntimeConfiguration *RuntimeConfig `json:"runtime_configuration"`
}

func (h *Handler) update(w http.ResponseWriter, r *http.Request) {
	appID, err := httpx.PathUUID(r, "applicationID", "application")
	if err != nil {
		httpx.Error(w, r, err)
		return
	}
	var req updateApplicationRequest
	if err := httpx.DecodeJSON(r, &req); err != nil {
		var syntaxErr interface{ Error() string }
		if errors.As(err, &syntaxErr) {
			// decode errors already carry a validation envelope
		}
		httpx.JSON(w, http.StatusUnprocessableEntity, httpx.ErrorResponse{Error: httpx.ErrorBody{Code: "VALIDATION_FAILED", Message: "request body is invalid; repository_id must be a UUID or null"}})
		return
	}
	if err := httpx.Validate(req); err != nil {
		httpx.Error(w, r, err)
		return
	}
	in := UpdateInput{
		Name: req.Name, RepositoryID: req.RepositoryID, DefaultBranch: req.DefaultBranch,
		Build: req.BuildConfiguration, Runtime: req.RuntimeConfiguration,
	}
	app, err := h.svc.Update(r.Context(), appID, identity.MustUser(r.Context()).ID, in)
	if err != nil {
		httpx.Error(w, r, err)
		return
	}
	httpx.JSON(w, http.StatusOK, app)
}

func (h *Handler) remove(w http.ResponseWriter, r *http.Request) {
	appID, err := httpx.PathUUID(r, "applicationID", "application")
	if err != nil {
		httpx.Error(w, r, err)
		return
	}
	if err := h.svc.Delete(r.Context(), appID, identity.MustUser(r.Context()).ID); err != nil {
		httpx.Error(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
