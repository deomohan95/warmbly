package emailsend

import (
	"testing"

	"github.com/google/uuid"
	"github.com/warmbly/warmbly/internal/errx"
	"github.com/warmbly/warmbly/internal/models"
)

func TestDirectSendRejectsWarmupOnlyMailbox(t *testing.T) {
	org := uuid.New()
	s := &emailSendService{emailRepo: &fakeSendEmailRepo{account: &models.Email{
		ID: uuid.New(), OrganizationID: &org, Vendor: "composio",
	}}}
	_, xerr := s.SendEmail(t.Context(), uuid.New(), org, uuid.New(), &SendEmailRequest{
		To: []string{"person@example.test"}, Subject: "Hello", BodyPlain: "Hi",
	})
	if xerr == nil || xerr.Code != errx.BadRequest {
		t.Fatalf("error = %v", xerr)
	}
}
