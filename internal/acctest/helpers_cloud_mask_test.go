package acctest

import (
	"bytes"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// forgetMasked removes synthetic IDs so a repeated run (-count=N) starts clean.
func forgetMasked(t *testing.T, ids ...string) {
	t.Helper()
	t.Cleanup(func() {
		for _, id := range ids {
			maskedCloudIDs.Delete(id)
		}
	})
}

func TestMaskCloudIDInCI(t *testing.T) {
	forgetMasked(t, "cld_masktest_off", "cld_masktest_on")
	var out bytes.Buffer
	t.Setenv("GITHUB_ACTIONS", "")
	maskCloudIDInCI(&out, "cld_masktest_off")
	if out.Len() != 0 {
		t.Fatalf("must print nothing outside GitHub Actions, got %q", out.String())
	}
	t.Setenv("GITHUB_ACTIONS", "true")
	maskCloudIDInCI(&out, "cld_masktest_on")
	maskCloudIDInCI(&out, "cld_masktest_on")
	maskCloudIDInCI(&out, "")
	if got, want := out.String(), "::add-mask::cld_masktest_on\n"; got != want {
		t.Fatalf("got %q, want exactly one %q", got, want)
	}
}

// slowWriter signals when a write starts, then finishes it after a delay.
type slowWriter struct {
	started chan struct{}
	done    atomic.Bool
}

func (w *slowWriter) Write(p []byte) (int, error) {
	close(w.started)
	time.Sleep(100 * time.Millisecond)
	w.done.Store(true)
	return len(p), nil
}

// A second caller must not return, and so must not be able to log the ID,
// until the first caller's add-mask line has been written.
func TestMaskCloudIDInCIBlocksConcurrentCallers(t *testing.T) {
	t.Setenv("GITHUB_ACTIONS", "true")
	forgetMasked(t, "cld_masktest_race")
	w := &slowWriter{started: make(chan struct{})}
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		maskCloudIDInCI(w, "cld_masktest_race")
	}()
	<-w.started
	maskCloudIDInCI(&bytes.Buffer{}, "cld_masktest_race")
	if !w.done.Load() {
		t.Error("second caller returned before the add-mask line was written")
	}
	wg.Wait()
}
