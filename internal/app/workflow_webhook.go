package app

import "streambridge/internal/webhook"

// NotifyWorkflow resolves the receiver by its ID in the running revision.
// Use the same queue and worker as health alerts. This method never performs
// HTTP I/O or writes the spool while holding the gateway configuration lock.
func (g *Gateway) NotifyWorkflow(notice webhook.WorkflowNotice) (string, error) {
	if Lite || g == nil {
		return "", webhook.ErrUnavailable
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.cfg == nil {
		return "", webhook.ErrUnavailable
	}
	if g.cfg.Webhook.ID == notice.Receiver {
		return g.webhook.NotifyWorkflow(notice)
	}
	for i, spec := range g.cfg.Webhooks {
		if spec.ID == notice.Receiver && i < len(g.webhooks) {
			return g.webhooks[i].NotifyWorkflow(notice)
		}
	}
	return "", webhook.ErrUnavailable
}
