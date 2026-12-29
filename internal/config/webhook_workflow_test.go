package config

import (
	"strings"
	"testing"
)

func TestWorkflowWebhookReceiverIDs(t *testing.T) {
	cfg := validConfig()
	cfg.Webhook = WebhookConfig{ID: "operations", WorkflowEvents: true, Endpoint: "${OPERATIONS_WEBHOOK}"}
	cfg.Webhooks = []WebhookConfig{{ID: "backup-1", Disabled: true, WorkflowEvents: true, Endpoint: "${BACKUP_WEBHOOK}"}}
	if err := cfg.ValidateTemplate(); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		id   string
		want string
	}{
		{"", "required"}, {"operations", "duplicate receiver ID"}, {"*", "valid receiver ID"}, {"../ops", "valid receiver ID"},
	} {
		cfg.Webhooks[0].ID = test.id
		if err := cfg.ValidateTemplate(); err == nil || !strings.Contains(err.Error(), test.want) {
			t.Fatalf("invalid ID accepted or wrong error: %v", err)
		}
	}
	cfg.Webhook.WorkflowEvents = false
	cfg.Webhook.ID = ""
	cfg.Webhooks[0].WorkflowEvents = false
	cfg.Webhooks[0].ID = ""
	if err := cfg.ValidateTemplate(); err != nil {
		t.Fatal("existing unnamed receivers must remain valid", err)
	}
}
