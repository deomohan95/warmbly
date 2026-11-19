package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/warmbly/warmbly/internal/api/middleware"
	"github.com/warmbly/warmbly/internal/app/fleetnode"
	"github.com/warmbly/warmbly/internal/app/nodescope"
	"github.com/warmbly/warmbly/internal/errx"
	"github.com/warmbly/warmbly/internal/models"
	"github.com/warmbly/warmbly/internal/pkg/nodeauth"
	"github.com/warmbly/warmbly/internal/repository"
)

type composioMailHandlerStub struct {
	mailbox uuid.UUID
	request models.ComposioMailRequest
	calls   int
}

func (s *composioMailHandlerStub) Execute(_ context.Context, mailbox uuid.UUID, request models.ComposioMailRequest) (*models.ComposioMailResponse, *errx.Error) {
	s.mailbox, s.request, s.calls = mailbox, request, s.calls+1
	return &models.ComposioMailResponse{Data: []byte(`{"id":"m1"}`)}, nil
}

func TestInternalComposioMailRequiresNodeAndAssignedMailbox(t *testing.T) {
	setInstanceEnv(t)
	t.Setenv("NODE_REQUIRE_NODE_CREDENTIAL", "true")
	worker, mailbox, otherMailbox, user, org := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
	fleet := &fleetOf{roles: map[uuid.UUID]models.NodeRole{worker: models.NodeRoleWorker}, hashes: map[uuid.UUID]string{}}
	fleetService := fleetnode.New(fleet, nil, joinSettings{})
	credential, err := fleetService.IssueNodeCredential(t.Context(), worker)
	if err != nil {
		t.Fatal(err)
	}
	stub := &composioMailHandlerStub{}
	h := &Handler{
		ComposioMail: stub,
		NodeScope: nodescope.New(&scopeRepo{
			roles: map[uuid.UUID]models.NodeRole{worker: models.NodeRoleWorker}, worker: worker,
			mailbox: repositoryNodeMailbox(mailbox, user, org),
		}, nil),
	}
	m := &middleware.Handler{NodeCredentials: fleetService}
	router := gin.New()
	router.POST("/api/v1/internal/composio/mailboxes/:id/action", m.NodeAuthMiddleware(), h.InternalComposioMailAction)

	call := func(id uuid.UUID, authenticated bool, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/internal/composio/mailboxes/"+id.String()+"/action", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		if authenticated {
			req.Header.Set(nodeauth.IDHeader, worker.String())
			req.Header.Set(nodeauth.CredentialHeader, credential)
		}
		out := httptest.NewRecorder()
		router.ServeHTTP(out, req)
		return out
	}

	if got := call(mailbox, false, `{"operation":"send"}`); got.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated = %d", got.Code)
	}
	if got := call(otherMailbox, true, `{"operation":"send"}`); got.Code != http.StatusNotFound {
		t.Fatalf("unassigned mailbox = %d, body %s", got.Code, got.Body.String())
	}
	if stub.calls != 0 {
		t.Fatal("an unassigned mailbox reached the broker")
	}
	if got := call(mailbox, true, `{"operation":"send","arguments":{"subject":"hello"}}`); got.Code != http.StatusOK {
		t.Fatalf("assigned mailbox = %d, body %s", got.Code, got.Body.String())
	}
	if stub.calls != 1 || stub.mailbox != mailbox || stub.request.Operation != models.ComposioMailSend {
		t.Fatalf("broker call = %+v", stub)
	}
	if got := call(mailbox, true, `{"operation":"send","api_key":"attacker"}`); got.Code != http.StatusBadRequest {
		t.Fatalf("unknown secret field = %d", got.Code)
	}
	if stub.calls != 1 {
		t.Fatal("a request carrying a key reached the broker")
	}
}

func repositoryNodeMailbox(id, user, org uuid.UUID) repository.NodeMailbox {
	return repository.NodeMailbox{ID: id, UserID: user, OrganizationID: &org}
}
