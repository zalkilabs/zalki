//go:build darwin || linux

package bus

import (
	"os/exec"
	"testing"
	"time"

	"github.com/zalkilabs/zalki/internal/model"
	"github.com/zalkilabs/zalki/internal/procwatch"
)

func startChild(t *testing.T) (*exec.Cmd, model.ProcessRef) {
	t.Helper()
	child := exec.CommandContext(t.Context(), "sleep", "30")
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = child.Process.Kill(); _ = child.Wait() })
	p, err := procwatch.Read(child.Process.Pid)
	if err != nil {
		t.Fatal(err)
	}
	return child, model.ProcessRef{PID: p.PID, Start: p.Start, Role: "client"}
}

// End to end with the real source: the sweep is set so long it cannot be what
// delivers the notices.
func TestObserverNoticesAKilledChildWithoutTheSweep(t *testing.T) {
	service := newTestService(t)
	counter := &noticeCounter{}
	service.Deliver = counter.hook
	child, ref := startChild(t)
	watchedTarget(t, service, &ref)
	runObserver(t, service, neverSweeps, procwatch.NewSource)
	time.Sleep(300 * time.Millisecond)
	if counter.count() != 0 {
		t.Fatal("noticed while the process was running")
	}
	if err := child.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = child.Wait()
	// The sweep never runs, so a notice at all comes from the kernel event of the
	// real source; waitFor only guards against a hang, it does not time the notice.
	waitFor(t, "ended notice", func() bool { return counter.count() == 1 })
	time.Sleep(200 * time.Millisecond)
	if counter.count() != 1 {
		t.Fatalf("delivered %d notices", counter.count())
	}
}

func TestObserverPicksUpAWatchArmedLaterThroughTheRealDirectoryEvent(t *testing.T) {
	service := newTestService(t)
	counter := &noticeCounter{}
	service.Deliver = counter.hook
	child, ref := startChild(t)
	stop := runObserver(t, service, neverSweeps, procwatch.NewSource)
	defer stop()
	time.Sleep(200 * time.Millisecond) // let the observer start and watch the empty directory
	watchedTarget(t, service, &ref)
	time.Sleep(300 * time.Millisecond) // directory event, settle, owner registration
	if err := child.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = child.Wait()
	waitFor(t, "ended notice for a watch armed after the observer started", func() bool { return counter.count() == 1 })
}

func TestTwoObserversWithRealSourcesDeliverOneNotice(t *testing.T) {
	first := newTestService(t)
	counter := &noticeCounter{}
	first.Deliver = counter.hook
	second := Service{Store: first.Store, Deliver: counter.hook}
	child, ref := startChild(t)
	watchedTarget(t, first, &ref)
	runObserver(t, first, neverSweeps, procwatch.NewSource)
	runObserver(t, second, neverSweeps, procwatch.NewSource)
	time.Sleep(300 * time.Millisecond)
	if err := child.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = child.Wait()
	waitFor(t, "ended notice", func() bool { return counter.count() >= 1 })
	time.Sleep(300 * time.Millisecond)
	if counter.count() != 1 {
		t.Fatalf("delivered %d notices", counter.count())
	}
}
