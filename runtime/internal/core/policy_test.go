package core

import (
	"context"
	"testing"
)

func TestAnExplicitlyEmptyAutoApproveAllowsNothing(t *testing.T) {
	for name, tc := range map[string]struct {
		autoApprove []Risk
		want        PolicyAction
	}{
		"unset": {nil, PolicyAllow},
		"empty": {[]Risk{}, PolicyAsk},
		"exec":  {[]Risk{RiskExec}, PolicyAsk},
	} {
		sess, err := NewSession(SessionOptions{
			Providers:   makeTestRegistry(replyingProvider(nil)),
			Provider:    "scripted",
			AutoApprove: tc.autoApprove,
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = sess.Dispose(context.Background()) })
		got, err := sess.policy.Evaluate(context.Background(), PolicyRequest{Tool: "read_file", Risk: RiskRead})
		if err != nil {
			t.Fatal(err)
		}
		if got.Action != tc.want {
			t.Errorf("%s: a read is decided %q, want %q", name, got.Action, tc.want)
		}
	}
}
