package release

import (
	"errors"
	"testing"
)

// A rollback goes on past a refusal of a setting the control plane would not
// enforce, never past the one that keeps a private change unpublished.
func TestWhichRefusalsARollbackPasses(t *testing.T) {
	reader := &BundleReader{}
	policy := DefaultDeliveryPolicy()
	policy.ErrorBudget = &ShapeErrorBudget{Mode: DeliveryEnforce}
	unjudged := reader.CheckErrorBudget(Shape{DeliveryPolicy: &policy})
	if !errors.Is(unjudged, ErrRefused) || !errors.Is(unjudged, ErrRefusedUnlessRollback) {
		t.Errorf("error budget = %v, want a refusal a rollback passes", unjudged)
	}
	private := false
	published := reader.CheckPrivateChanges(Shape{Changes: map[string]ShapeChange{"ranker": {Public: &private}}})
	if !errors.Is(published, ErrRefused) || errors.Is(published, ErrRefusedUnlessRollback) {
		t.Errorf("private change = %v, want a refusal that stops a rollback too", published)
	}
}
