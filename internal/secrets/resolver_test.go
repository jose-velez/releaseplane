package secrets

import (
	"context"
	"testing"
)

func TestEnvironmentReferenceIsExplicit(t *testing.T) {
	t.Setenv("RELEASEPLANE_TEST_TOKEN", "secret-value")
	value, err := (LocalResolver{}).Resolve(context.Background(), "env://RELEASEPLANE_TEST_TOKEN")
	if err != nil || value != "secret-value" {
		t.Fatalf("value=%q err=%v", value, err)
	}
	if _, err := (LocalResolver{}).Resolve(context.Background(), "env://MISSING_RELEASEPLANE_TOKEN"); err == nil {
		t.Fatal("expected missing secret error")
	}
}

func TestRejectsUnsupportedOrUnsafeReference(t *testing.T) {
	for _, reference := range []string{"file:///tmp/key", "env://../TOKEN", "TOKEN"} {
		if _, err := (LocalResolver{}).Resolve(context.Background(), reference); err == nil {
			t.Fatalf("expected %q rejected", reference)
		}
	}
}
