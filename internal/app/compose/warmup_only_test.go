package compose

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/warmbly/warmbly/internal/errx"
	"github.com/warmbly/warmbly/internal/models"
	"github.com/warmbly/warmbly/internal/repository"
)

type warmupOnlyEmailRepo struct {
	repository.EmailRepository
	accounts []models.Email
}

func (r warmupOnlyEmailRepo) GetAllActiveInScope(context.Context, repository.AccountScope) ([]models.Email, *errx.Error) {
	return r.accounts, nil
}

type warmupOnlyComposeRepo struct{ repository.ComposeRepository }

func (warmupOnlyComposeRepo) TodaySentCounts(context.Context, []uuid.UUID) (map[uuid.UUID]int, error) {
	return map[uuid.UUID]int{}, nil
}

func TestCandidatesExcludeWarmupOnlyMailboxes(t *testing.T) {
	org := uuid.New()
	sending := models.Email{ID: uuid.New(), OrganizationID: &org, CampaignLimit: 30}
	warmupOnly := models.Email{ID: uuid.New(), OrganizationID: &org, Vendor: "composio", CampaignLimit: 0}
	s := NewService(warmupOnlyEmailRepo{accounts: []models.Email{warmupOnly, sending}}, warmupOnlyComposeRepo{})

	candidates, xerr := s.Candidates(t.Context(), uuid.New(), org, "")
	if xerr != nil || len(candidates) != 1 || candidates[0].Account.ID != sending.ID {
		t.Fatalf("candidates = %+v, error = %v", candidates, xerr)
	}
}
