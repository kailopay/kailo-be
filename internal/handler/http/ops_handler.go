package httpapi

import (
	"context"
	"log/slog"
	"net/http"

	"github.com/febry3/kailopay-be/internal/usecase"
	"github.com/gin-gonic/gin"
)

type OpsService interface {
	Reconcile(ctx context.Context) (usecase.ReserveReconciliation, error)
}

// OpsHandler exposes operator-only custody reconciliation. It is registered
// behind RequireOperatorToken and must never be mounted on a public route.
type OpsHandler struct {
	service OpsService
	logger  *slog.Logger
}

func NewOpsHandler(service OpsService, logger *slog.Logger) *OpsHandler {
	if logger == nil {
		logger = slog.Default()
	}
	return &OpsHandler{service: service, logger: logger}
}

func (h *OpsHandler) ReserveReconciliation(c *gin.Context) {
	reconciliation, err := h.service.Reconcile(c.Request.Context())
	if err != nil {
		h.logger.ErrorContext(c.Request.Context(), "reserve reconciliation failed", slog.Any("error", err))
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "reserve reconciliation unavailable"})
		return
	}
	c.JSON(http.StatusOK, reconciliation)
}
