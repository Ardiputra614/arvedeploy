package worker

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/arvedeploy/arvedeploy/internal/acme"
	"github.com/arvedeploy/arvedeploy/internal/models"
	"github.com/arvedeploy/arvedeploy/internal/traffic"
)

// CertIssuer requests a TLS certificate for a hostname (HTTP-01 via nginx).
type CertIssuer interface {
	Issue(ctx context.Context, hostname string) (time.Time, error)
}

// issuePendingCertificates requests certificates for the project's domains
// that do not have one yet, now that nginx serves the hostname and the ACME
// challenge path. Failures never fail the deployment: the site stays on HTTP
// and the domain is marked failed so it can be retried from the dashboard.
func (w *Worker) issuePendingCertificates(ctx context.Context, proj *models.Project, active *models.Release, logStep func(level, msg string)) {
	if w.Certs == nil || !w.AutoTLS {
		return
	}
	domains, err := w.Store.ListDomains(ctx, proj.ID)
	if err != nil {
		logStep("warn", "Could not list domains for TLS: "+err.Error())
		return
	}
	issued := 0
	for i := range domains {
		dom := &domains[i]
		if dom.TLSStatus != "pending" {
			continue
		}
		expires, err := w.Certs.Issue(ctx, dom.Hostname)
		if errors.Is(err, acme.ErrEmailNotConfigured) {
			// Nothing was requested; keep the domains pending so the next
			// deploy, or Buat HTTPS, requests them once the email is set.
			logStep("warn", "HTTPS not requested: set the Let's Encrypt email in Settings > HTTPS, then click Buat HTTPS in the Domain tab")
			break
		}
		now := time.Now().UTC()
		dom.LastCheckedAt = &now
		if err != nil {
			dom.TLSStatus = "failed"
			_ = w.Store.UpdateDomain(ctx, dom)
			logStep("warn", fmt.Sprintf("HTTPS certificate for %s failed; site stays on HTTP until retried: %v", dom.Hostname, err))
			continue
		}
		if errors.Is(traffic.CheckCertificate(w.CertRoot, dom.Hostname), traffic.ErrCertificateUnreadable) {
			dom.TLSStatus = "failed"
			_ = w.Store.UpdateDomain(ctx, dom)
			logStep("warn", fmt.Sprintf("HTTPS certificate for %s was issued, but %v", dom.Hostname, traffic.ErrCertificateUnreadable))
			continue
		}
		dom.TLSStatus = "active"
		if !expires.IsZero() {
			dom.ExpiresAt = &expires
		}
		_ = w.Store.UpdateDomain(ctx, dom)
		issued++
		logStep("info", "HTTPS certificate issued for "+dom.Hostname)
	}
	if issued > 0 {
		unlock, err := w.Store.LockProjectTraffic(ctx, proj.ID)
		if err != nil {
			logStep("warn", "Certificates issued but nginx could not be updated: "+err.Error())
			return
		}
		defer unlock()
		// Re-read under the lock: re-applying a stale release would undo a
		// rollback that happened while certificates were being issued.
		if current, err := w.Store.GetActiveRelease(ctx, proj.ID); err == nil {
			active = current
		}
		if err := w.Switcher.Switch(ctx, proj, active); err != nil {
			logStep("warn", "Certificates issued but nginx could not be updated: "+err.Error())
		}
	}
}
