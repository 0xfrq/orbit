package secrets

import (
	"log/slog"
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/orbit-platform/orbit/internal/identity"
	"github.com/orbit-platform/orbit/internal/platform/httpx"
)

type Handler struct {
	svc    *Service
	logger *slog.Logger
}

func NewHandler(svc *Service, logger *slog.Logger) *Handler {
	return &Handler{svc: svc, logger: logger}
}

// Mount registers configuration routes on a protected /api/v1 router.
func (h *Handler) Mount(r chi.Router) {
	r.Get("/environments/{environmentID}/variables", h.list)
	r.Put("/environments/{environmentID}/variables", h.put)
	r.Delete("/environments/{environmentID}/variables/{name}", h.remove)
}

func (h *Handler) list(w http.ResponseWriter, r *http.Request) {
	envID, err := httpx.PathUUID(r, "environmentID", "environment")
	if err != nil {
		httpx.Error(w, r, err)
		return
	}
	items, err := h.svc.List(r.Context(), envID, identity.MustUser(r.Context()).ID)
	if err != nil {
		httpx.Error(w, r, err)
		return
	}
	httpx.JSON(w, http.StatusOK, map[string]any{"items": items})
}

type putRequest struct {
	Variables map[string]string `json:"variables"`
	Secrets   map[string]string `json:"secrets"`
}

func (h *Handler) put(w http.ResponseWriter, r *http.Request) {
	envID, err := httpx.PathUUID(r, "environmentID", "environment")
	if err != nil {
		httpx.Error(w, r, err)
		return
	}
	var req putRequest
	if err := httpx.DecodeJSON(r, &req); err != nil {
		httpx.Error(w, r, err)
		return
	}
	items, err := h.svc.Put(r.Context(), envID, identity.MustUser(r.Context()).ID, req.Variables, req.Secrets)
	if err != nil {
		httpx.Error(w, r, err)
		return
	}
	httpx.JSON(w, http.StatusOK, map[string]any{"items": items})
}

func (h *Handler) remove(w http.ResponseWriter, r *http.Request) {
	envID, err := httpx.PathUUID(r, "environmentID", "environment")
	if err != nil {
		httpx.Error(w, r, err)
		return
	}
	if err := h.svc.Delete(r.Context(), envID, identity.MustUser(r.Context()).ID, chi.URLParam(r, "name")); err != nil {
		httpx.Error(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
