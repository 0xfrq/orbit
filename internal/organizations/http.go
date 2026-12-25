package organizations

import (
	"log/slog"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/orbit-platform/orbit/internal/authz"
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

// Mount registers organization routes; the parent router must already apply
// identity.Service.RequireAuth.
func (h *Handler) Mount(r chi.Router) {
	r.Post("/organizations", h.create)
	r.Get("/organizations", h.list)
	r.Get("/organizations/{orgID}", h.get)
	r.Patch("/organizations/{orgID}", h.update)
	r.Get("/organizations/{orgID}/members", h.listMembers)
	r.Post("/organizations/{orgID}/members", h.invite)
	r.Patch("/organizations/{orgID}/members/{userID}", h.updateMember)
	r.Delete("/organizations/{orgID}/members/{userID}", h.removeMember)
}

func pathUUID(r *http.Request, name string) (uuid.UUID, error) {
	id, err := uuid.Parse(chi.URLParam(r, name))
	if err != nil {
		return uuid.Nil, apperr.Invalid(name, "must be a valid UUID")
	}
	return id, nil
}

func (h *Handler) create(w http.ResponseWriter, r *http.Request) {
	user := identity.MustUser(r.Context())
	var req struct {
		Name string `json:"name" validate:"required,min=1,max=100"`
	}
	if err := httpx.DecodeJSON(r, &req); err != nil {
		httpx.Error(w, r, err)
		return
	}
	if err := httpx.Validate(req); err != nil {
		httpx.Error(w, r, err)
		return
	}
	org, err := h.svc.Create(r.Context(), user.ID, req.Name)
	if err != nil {
		httpx.Error(w, r, err)
		return
	}
	httpx.JSON(w, http.StatusCreated, org)
}

func (h *Handler) list(w http.ResponseWriter, r *http.Request) {
	user := identity.MustUser(r.Context())
	orgs, err := h.svc.List(r.Context(), user.ID)
	if err != nil {
		httpx.Error(w, r, err)
		return
	}
	httpx.JSON(w, http.StatusOK, httpx.ListResponse[Organization]{Items: orgs})
}

func (h *Handler) get(w http.ResponseWriter, r *http.Request) {
	user := identity.MustUser(r.Context())
	orgID, err := pathUUID(r, "orgID")
	if err != nil {
		httpx.Error(w, r, err)
		return
	}
	role, err := h.svc.Authorize(r.Context(), orgID, user.ID, authz.OrgRead)
	if err != nil {
		httpx.Error(w, r, err)
		return
	}
	org, err := h.svc.Get(r.Context(), user.ID, orgID)
	if err != nil {
		httpx.Error(w, r, err)
		return
	}
	org.Role = role
	httpx.JSON(w, http.StatusOK, org)
}

func (h *Handler) update(w http.ResponseWriter, r *http.Request) {
	user := identity.MustUser(r.Context())
	orgID, err := pathUUID(r, "orgID")
	if err != nil {
		httpx.Error(w, r, err)
		return
	}
	var req struct {
		Name string `json:"name" validate:"required,min=1,max=100"`
	}
	if err := httpx.DecodeJSON(r, &req); err != nil {
		httpx.Error(w, r, err)
		return
	}
	if err := httpx.Validate(req); err != nil {
		httpx.Error(w, r, err)
		return
	}
	org, err := h.svc.Update(r.Context(), user.ID, orgID, req.Name)
	if err != nil {
		httpx.Error(w, r, err)
		return
	}
	httpx.JSON(w, http.StatusOK, org)
}

func (h *Handler) listMembers(w http.ResponseWriter, r *http.Request) {
	user := identity.MustUser(r.Context())
	orgID, err := pathUUID(r, "orgID")
	if err != nil {
		httpx.Error(w, r, err)
		return
	}
	members, err := h.svc.ListMembers(r.Context(), user.ID, orgID)
	if err != nil {
		httpx.Error(w, r, err)
		return
	}
	httpx.JSON(w, http.StatusOK, httpx.ListResponse[Member]{Items: members})
}

func (h *Handler) invite(w http.ResponseWriter, r *http.Request) {
	user := identity.MustUser(r.Context())
	orgID, err := pathUUID(r, "orgID")
	if err != nil {
		httpx.Error(w, r, err)
		return
	}
	var req struct {
		Email string `json:"email" validate:"required,email,max=320"`
		Role  string `json:"role" validate:"required,oneof=owner admin developer viewer"`
	}
	if err := httpx.DecodeJSON(r, &req); err != nil {
		httpx.Error(w, r, err)
		return
	}
	if err := httpx.Validate(req); err != nil {
		httpx.Error(w, r, err)
		return
	}
	member, err := h.svc.Invite(r.Context(), user.ID, orgID, req.Email, authz.Role(req.Role))
	if err != nil {
		httpx.Error(w, r, err)
		return
	}
	httpx.JSON(w, http.StatusCreated, member)
}

func (h *Handler) updateMember(w http.ResponseWriter, r *http.Request) {
	user := identity.MustUser(r.Context())
	orgID, err := pathUUID(r, "orgID")
	if err != nil {
		httpx.Error(w, r, err)
		return
	}
	targetID, err := pathUUID(r, "userID")
	if err != nil {
		httpx.Error(w, r, err)
		return
	}
	var req struct {
		Role string `json:"role" validate:"required,oneof=owner admin developer viewer"`
	}
	if err := httpx.DecodeJSON(r, &req); err != nil {
		httpx.Error(w, r, err)
		return
	}
	if err := httpx.Validate(req); err != nil {
		httpx.Error(w, r, err)
		return
	}
	member, err := h.svc.UpdateMemberRole(r.Context(), user.ID, orgID, targetID, authz.Role(req.Role))
	if err != nil {
		httpx.Error(w, r, err)
		return
	}
	httpx.JSON(w, http.StatusOK, member)
}

func (h *Handler) removeMember(w http.ResponseWriter, r *http.Request) {
	user := identity.MustUser(r.Context())
	orgID, err := pathUUID(r, "orgID")
	if err != nil {
		httpx.Error(w, r, err)
		return
	}
	targetID, err := pathUUID(r, "userID")
	if err != nil {
		httpx.Error(w, r, err)
		return
	}
	if err := h.svc.RemoveMember(r.Context(), user.ID, orgID, targetID); err != nil {
		httpx.Error(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
