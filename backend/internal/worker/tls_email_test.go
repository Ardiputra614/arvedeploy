package worker

import (
	"context"
	"testing"
	"time"

	"github.com/arvedeploy/arvedeploy/internal/acme"
	"github.com/arvedeploy/arvedeploy/internal/models"
)

type countingRunner struct{ calls int }

func (r *countingRunner) Run(context.Context, string, ...string) error {
	r.calls++
	return nil
}

// Without a Let's Encrypt email the deploy succeeds, nothing is requested and
// the domains stay pending so a later Buat HTTPS or deploy requests them.
func TestDeployWithoutACMEEmailKeepsDomainsPending(t *testing.T) {
	ctx := context.Background()
	w, st, releasesDir := newTestWorker(t, mockHealth{}, &mockSwitcher{})
	runner := &countingRunner{}
	w.Certs = &acme.Issuer{
		EmailFunc: func(context.Context) (string, error) { return "", nil },
		CertRoot:  t.TempDir(),
		Runner:    runner,
	}
	w.AutoTLS = true

	proj := &models.Project{ID: "p1", Name: "Web", Slug: "web", Preset: models.PresetReactStatic, Status: "configured", HealthCheckPath: "/"}
	dep := &models.Deployment{ID: "dep-1", ProjectID: "p1", CommitSHA: testCommitSHA, Status: models.StatusQueued, StartedAt: time.Now().UTC()}
	seedDeployment(t, st, proj, dep)
	for _, d := range []models.Domain{
		{ID: "d1", ProjectID: "p1", Hostname: "a.example.com", TLSStatus: "pending"},
		{ID: "d2", ProjectID: "p1", Hostname: "b.example.com", TLSStatus: "pending"},
	} {
		d := d
		_ = st.CreateDomain(ctx, &d)
	}
	stageStaticArtifact(t, releasesDir, proj.ID, testCommitSHA)
	if _, err := w.ProcessOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if got, _ := st.GetDeployment(ctx, "dep-1"); got.Status != models.StatusSuccess {
		t.Fatalf("a missing email must not fail the deployment: %+v", got)
	}
	if runner.calls != 0 {
		t.Fatalf("certbot must not run without an email, ran %d times", runner.calls)
	}
	domains, _ := st.ListDomains(ctx, "p1")
	for _, d := range domains {
		if d.TLSStatus != "pending" {
			t.Fatalf("%s: expected pending, got %q", d.Hostname, d.TLSStatus)
		}
	}
}
