package build

import "context"

type phaseKey struct{}

// WithPhaseReporter returns a context whose builds call report as they reach
// each step (models.PhaseCheckout, models.PhaseBuild), so the worker can show
// a deployment's progress while the build runs.
func WithPhaseReporter(ctx context.Context, report func(phase string)) context.Context {
	return context.WithValue(ctx, phaseKey{}, report)
}

// ReportPhase tells the reporter in ctx, if any, that a build reached phase.
func ReportPhase(ctx context.Context, phase string) {
	if report, ok := ctx.Value(phaseKey{}).(func(string)); ok && report != nil {
		report(phase)
	}
}
