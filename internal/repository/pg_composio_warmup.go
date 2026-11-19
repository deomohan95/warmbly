package repository

import (
	"context"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

// ComposioWarmupAccess keeps Composio's broker limited to verified warmup mail.
type ComposioWarmupAccess struct {
	db     *pgxpool.Pool
	warmup *warmupRepository
}

func NewComposioWarmupAccess(db *pgxpool.Pool) *ComposioWarmupAccess {
	return &ComposioWarmupAccess{db: db, warmup: &warmupRepository{db: db}}
}

func (r *ComposioWarmupAccess) MatchArrival(ctx context.Context, mailbox uuid.UUID, sender, messageID, subject string) (uuid.UUID, bool, error) {
	token, err := r.warmup.FindDeliveredWarmupToken(ctx, mailbox, sender, messageID, subject)
	if err != nil || token == nil {
		return uuid.Nil, false, err
	}
	return token.Token, true, nil
}

func (r *ComposioWarmupAccess) CanAct(ctx context.Context, mailbox, internalID uuid.UUID, providerHandle string) (bool, error) {
	providerHandle = strings.TrimSpace(providerHandle)
	if mailbox == uuid.Nil || internalID == uuid.Nil || providerHandle == "" {
		return false, nil
	}
	var allowed bool
	err := r.db.QueryRow(ctx, `SELECT EXISTS (
		SELECT 1 FROM warmup_received wr
		WHERE wr.email_account_id=$1 AND wr.internal_id=$2
		  AND (wr.provider_thread_id=$3 OR EXISTS (
		      SELECT 1 FROM email_message_map em
		      WHERE em.email_id=$1 AND em.id=$2 AND em.message_id=$3))
	)`, mailbox, internalID, providerHandle).Scan(&allowed)
	return allowed, err
}
