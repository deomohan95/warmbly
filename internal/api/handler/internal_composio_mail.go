package handler

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/warmbly/warmbly/internal/api/middleware"
	"github.com/warmbly/warmbly/internal/errx"
	"github.com/warmbly/warmbly/internal/models"
)

const maxComposioMailRequestBytes = 256 << 10

type ComposioMailService interface {
	Execute(context.Context, uuid.UUID, models.ComposioMailRequest) (*models.ComposioMailResponse, *errx.Error)
}

// InternalComposioMailAction is the credential-isolating worker broker. The
// route is node-authenticated and bound to the worker's mailbox assignment.
func (h *Handler) InternalComposioMailAction(c *gin.Context) {
	mailboxID, err := uuid.Parse(c.Param("id"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "valid mailbox id required"})
		return
	}
	nodeID, authenticated := middleware.AuthenticatedNodeID(c)
	if !authenticated || h.NodeScope == nil {
		c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "worker credential required"})
		return
	}
	allowed, scopeErr := h.NodeScope.WorkerMailbox(c.Request.Context(), nodeID, uuid.Nil, mailboxID)
	if scopeErr != nil {
		c.AbortWithStatusJSON(http.StatusServiceUnavailable, gin.H{"error": "node assignment could not be checked"})
		return
	}
	if !allowed {
		c.AbortWithStatusJSON(http.StatusNotFound, gin.H{"error": "not found"})
		return
	}
	if h.ComposioMail == nil {
		errX := errx.NewWithIdentifier(errx.ServiceUnavailable, "composio_unavailable", "Composio mail is not available on this instance.")
		errx.JSON(c, errX)
		return
	}

	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, maxComposioMailRequestBytes)
	decoder := json.NewDecoder(c.Request.Body)
	decoder.DisallowUnknownFields()
	var request models.ComposioMailRequest
	if err := decoder.Decode(&request); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid mail action"})
		return
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid mail action"})
		return
	}
	response, xerr := h.ComposioMail.Execute(c.Request.Context(), mailboxID, request)
	if xerr != nil {
		errx.JSON(c, xerr)
		return
	}
	c.JSON(http.StatusOK, response)
}
