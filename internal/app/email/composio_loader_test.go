package email

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/warmbly/warmbly/internal/models"
)

func TestComposioWorkerPayloadCarriesOnlyOpaqueIDs(t *testing.T) {
	org, connection := uuid.New(), uuid.New()
	account := &models.Email{
		ID: accountID(), UserID: uuid.NewString(), OrganizationID: &org,
		Email: "owner@gmail.com", Name: "Owner Name", Provider: string(models.InboxProviderGoogle),
		Vendor: "composio", VendorConnectionID: &connection, VendorMailboxID: "ca-123",
	}
	got, err := composioWorkerPayload(account)
	if err != nil {
		t.Fatal(err)
	}
	if got.Composio == nil || got.Composio.ConnectionID != connection || got.Composio.ConnectedAccountID != "ca-123" {
		t.Fatalf("payload = %+v", got)
	}
	if got.Type != models.InboxProviderGoogle || got.Sync != nil || got.Google != nil || got.Graph != nil || got.SmtpImap != nil || !got.Brokered {
		t.Fatalf("provider data or sync leaked into Composio payload: %+v", got)
	}
	raw, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(strings.ToLower(string(raw)), "api_key") || strings.Contains(string(raw), "secret") {
		t.Fatalf("worker payload carries a credential: %s", raw)
	}
}

func accountID() uuid.UUID { return uuid.MustParse("11111111-1111-4111-8111-111111111111") }
