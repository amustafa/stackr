package git

import (
	"testing"
	"time"
)

func TestReflogSelectorTime(t *testing.T) {
	got, ok := reflogSelectorTime("refs/remotes/origin/feat/x@{1766400000}")
	if !ok || !got.Equal(time.Unix(1766400000, 0)) {
		t.Fatalf("got %v, %v", got, ok)
	}
	for _, bad := range []string{"", "refs/remotes/origin/feat@{0", "origin/feat@{yesterday}", "origin/feat"} {
		if _, ok := reflogSelectorTime(bad); ok {
			t.Errorf("reflogSelectorTime(%q) ok, want not", bad)
		}
	}
}
