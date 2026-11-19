package tasks

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/warmbly/warmbly/internal/errx"
	"github.com/warmbly/warmbly/internal/models"
	"github.com/warmbly/warmbly/internal/repository"
)

type warmupOnlyTestEmailRepo struct {
	repository.EmailRepository
	account *models.Email
}

func (r warmupOnlyTestEmailRepo) GetByID(context.Context, uuid.UUID) (*models.Email, *errx.Error) {
	return r.account, nil
}

func TestCampaignTestSendRejectsWarmupOnlyMailbox(t *testing.T) {
	org := uuid.New()
	s := &tasksService{emailRepo: warmupOnlyTestEmailRepo{account: &models.Email{
		ID: uuid.New(), OrganizationID: &org, Vendor: "composio",
	}}}
	xerr := s.SendTestEmail(t.Context(), org, uuid.New(), "person@example.test", &models.Campaign{}, &models.Sequence{}, nil)
	if xerr == nil || xerr.Code != errx.BadRequest {
		t.Fatalf("error = %v", xerr)
	}
}
