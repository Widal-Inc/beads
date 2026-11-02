//go:build unix

package proxy

import (
	"errors"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/steveyegge/beads/internal/procid"
	"github.com/steveyegge/beads/internal/storage/dbproxy/util"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// spawnStopFailAfter only detects a hung start or Shutdown. It is far above
// shutdownSpawnWaitDeadline's components on purpose: a loaded -race runner
// can take seconds to fork/exec the child, and that must not fail the test.
const spawnStopFailAfter = 60 * time.Second

// holdStartBeforeExec makes the next proxy start block in its
// release-lock-before-exec window. entered closes once the start is parked
// there with its spawn marker published; closing release lets it exec.
func holdStartBeforeExec(t *testing.T, root string) (entered <-chan struct{}, release chan<- struct{}) {
	t.Helper()
	childPath := filepath.Join(root, "exit-child.sh")
	require.NoError(t, os.WriteFile(childPath, []byte("#!/bin/sh\nexit 0\n"), 0o700))

	previousResolve := ResolveExecutable
	previousHook := beforeProxyChildStart
	ResolveExecutable = func() (string, error) { return childPath, nil }
	enteredCh := make(chan struct{})
	releaseCh := make(chan struct{})
	var once sync.Once
	beforeProxyChildStart = func() {
		once.Do(func() {
			close(enteredCh)
			<-releaseCh
		})
	}
	t.Cleanup(func() {
		ResolveExecutable = previousResolve
		beforeProxyChildStart = previousHook
	})
	return enteredCh, releaseCh
}

// runShutdownDuringHeldStart parks a start before exec, runs Shutdown
// concurrently, holds the window for hold, then lets the start proceed and
// asserts the start aborts and Shutdown succeeds without leaving a marker.
func runShutdownDuringHeldStart(t *testing.T, hold time.Duration) {
	t.Helper()
	root := t.TempDir()
	entered, release := holdStartBeforeExec(t, root)

	startDone := make(chan error, 1)
	go func() {
		_, err := GetCreateDatabaseProxyServerEndpoint(root, externalOpenOpts(root))
		startDone <- err
	}()
	select {
	case <-entered:
	case <-time.After(spawnStopFailAfter):
		t.Fatal("start did not reach injected pre-exec delay")
	}

	stopDone := make(chan error, 1)
	go func() { stopDone <- Shutdown(root) }()
	select {
	case err := <-stopDone:
		t.Fatalf("Shutdown returned during delayed start: %v", err)
	case <-time.After(hold):
		// The injected hook, rather than scheduler timing, holds the exact
		// historical release-lock-before-Start window open.
	}

	close(release)
	select {
	case err := <-startDone:
		require.Error(t, err)
		assert.True(t, errors.Is(err, errStartInterrupted), "start error = %v", err)
	case <-time.After(spawnStopFailAfter):
		t.Fatal("start did not terminate after concurrent shutdown")
	}
	select {
	case err := <-stopDone:
		require.NoError(t, err)
	case <-time.After(spawnStopFailAfter):
		t.Fatal("Shutdown did not finish after delayed start resolved")
	}

	assert.NoFileExists(t, filepath.Join(root, spawnMarkerFileName))
}

// parkStart starts a proxy and parks it before exec with its spawn marker
// published. The returned resolve lets the start exec, abort on Shutdown's
// advanced stop epoch and clear its own marker, and returns the start's
// error once it has; later calls return the same error.
func parkStart(t *testing.T, root string) (resolve func() error) {
	t.Helper()
	entered, release := holdStartBeforeExec(t, root)
	startDone := make(chan error, 1)
	go func() {
		_, err := GetCreateDatabaseProxyServerEndpoint(root, externalOpenOpts(root))
		startDone <- err
	}()
	select {
	case <-entered:
	case <-time.After(spawnStopFailAfter):
		t.Fatal("start did not reach injected pre-exec delay")
	}

	var once sync.Once
	var startErr error
	return func() error {
		once.Do(func() {
			close(release)
			select {
			case startErr = <-startDone:
			case <-time.After(spawnStopFailAfter):
				startErr = errors.New("start did not terminate after concurrent shutdown")
			}
		})
		return startErr
	}
}

// hookMarkerVerify runs hook before each identity verification, passing the
// 1-based call number. In these tests no proxy record exists, so every call
// is a check of the spawn marker's owner. A non-nil error from hook fails
// that verification; otherwise the real one runs.
func hookMarkerVerify(t *testing.T, hook func(call int) error) {
	t.Helper()
	previous := verifyProcessIdentity
	var calls atomic.Int32
	verifyProcessIdentity = func(pid int, tok procid.Token) (bool, error) {
		if err := hook(int(calls.Add(1))); err != nil {
			return false, err
		}
		return previous(pid, tok)
	}
	t.Cleanup(func() { verifyProcessIdentity = previous })
}

// shutdownOrFail runs Shutdown, failing the test if it hangs.
func shutdownOrFail(t *testing.T, root string) error {
	t.Helper()
	stopDone := make(chan error, 1)
	go func() { stopDone <- Shutdown(root) }()
	select {
	case err := <-stopDone:
		return err
	case <-time.After(spawnStopFailAfter):
		t.Fatal("Shutdown hung")
		return nil
	}
}

// TestShutdownWaitsForStartDelayedBeforeExec parks a start before exec with
// its spawn marker published and has Shutdown check that live marker several
// times, then resolves the start (exec, abort on the advanced stop epoch,
// clear of its own marker) entirely inside one of those checks. That is the
// interleaving behind #7158: checks made under proxy.lock kept taking the lock
// the start needs to clear its marker, the clear's bounded retry gave up, and
// Shutdown waited out the marker it left behind. No check of a live marker
// may hold proxy.lock, and Shutdown must see the clear and succeed.
func TestShutdownWaitsForStartDelayedBeforeExec(t *testing.T) {
	root := t.TempDir()
	resolveStart := parkStart(t, root)

	var (
		lockErr         atomic.Pointer[error] // from the first check that could not take proxy.lock
		resolvedInCheck atomic.Bool
	)
	hookMarkerVerify(t, func(call int) error {
		if lock, err := util.TryLock(filepath.Join(root, LockFileName)); err != nil {
			lockErr.CompareAndSwap(nil, &err)
		} else {
			lock.Unlock()
		}
		if call == 4 {
			resolvedInCheck.Store(true)
			_ = resolveStart()
		}
		return nil
	})

	stopErr := shutdownOrFail(t, root)
	startErr := resolveStart() // no-op unless Shutdown returned before its 4th check

	if err := lockErr.Load(); err != nil {
		t.Fatalf("Shutdown checked the live start's spawn marker while proxy.lock was unavailable: %v", *err)
	}
	require.NoError(t, stopErr)
	require.True(t, resolvedInCheck.Load(), "Shutdown returned while the start was parked")
	require.ErrorIs(t, startErr, errStartInterrupted)
	assert.NoFileExists(t, filepath.Join(root, spawnMarkerFileName))
}

// A lock-free check that cannot verify the marker's owner reports no live
// start, so Shutdown takes proxy.lock. The re-check under the lock must still
// see the parked start and make Shutdown wait for it.
func TestShutdownLockedRecheckWaitsForLiveStart(t *testing.T) {
	root := t.TempDir()
	resolveStart := parkStart(t, root)

	var resolvedInCheck atomic.Bool
	hookMarkerVerify(t, func(call int) error {
		switch call {
		case 1: // the lock-free check
			return errors.New("transient identity verification failure")
		case 3: // the next lock-free check, reached only if the locked re-check waited
			resolvedInCheck.Store(true)
			_ = resolveStart()
		}
		return nil
	})

	stopErr := shutdownOrFail(t, root)
	startErr := resolveStart()

	require.NoError(t, stopErr)
	require.True(t, resolvedInCheck.Load(), "Shutdown returned while the start was parked")
	require.ErrorIs(t, startErr, errStartInterrupted)
	assert.NoFileExists(t, filepath.Join(root, spawnMarkerFileName))
}

// A start can publish its marker after Shutdown's lock-free check found none
// and before Shutdown takes proxy.lock. The re-check under the lock must see
// it, and Shutdown must wait until the marker is cleared.
func TestShutdownWaitsForMarkerPublishedBeforeItsLock(t *testing.T) {
	root := t.TempDir()
	markerPath := filepath.Join(root, spawnMarkerFileName)
	birth, err := procid.Capture(os.Getpid())
	require.NoError(t, err)

	var publishOnce sync.Once
	previousHook := afterSpawnMarkerLockFreeCheck
	afterSpawnMarkerLockFreeCheck = func() {
		publishOnce.Do(func() {
			// This test process is the marker's live owner.
			if err := writeSpawnMarker(root, spawnMarker{
				Schema:      1,
				PID:         os.Getpid(),
				Birth:       string(birth),
				StartedUnix: time.Now().Unix(),
			}); err != nil {
				t.Errorf("publish spawn marker: %v", err)
			}
		})
	}
	t.Cleanup(func() { afterSpawnMarkerLockFreeCheck = previousHook })

	var cleared atomic.Bool
	hookMarkerVerify(t, func(call int) error {
		// Call 1 is the locked re-check. Call 2 is the next lock-free check,
		// reached only if that re-check made Shutdown wait; the start clears
		// its marker there.
		if call == 2 {
			cleared.Store(true)
			if err := os.Remove(markerPath); err != nil {
				t.Errorf("clear spawn marker: %v", err)
			}
		}
		return nil
	})

	require.NoError(t, shutdownOrFail(t, root))
	require.True(t, cleared.Load(), "Shutdown returned while a live start's marker was present")
	assert.NoFileExists(t, markerPath)
}

// clearOwnSpawnMarker retries a delete that fails, as one does on Windows
// while a waiter's lock-free read holds the marker open, instead of leaving a
// live-owner marker behind.
func TestClearOwnSpawnMarkerRetriesFailedDelete(t *testing.T) {
	root := t.TempDir()
	own := spawnMarker{Schema: 1, PID: os.Getpid(), Birth: "this-start", StartedUnix: time.Now().Unix()}
	require.NoError(t, writeSpawnMarker(root, own))

	attempts := 0
	previousRemove := removeSpawnMarkerFile
	removeSpawnMarkerFile = func(name string) error {
		attempts++
		if attempts <= 3 {
			return &os.PathError{Op: "remove", Path: name, Err: errors.New("simulated sharing violation")}
		}
		return previousRemove(name)
	}
	t.Cleanup(func() { removeSpawnMarkerFile = previousRemove })

	require.NoError(t, clearOwnSpawnMarker(root, own))
	assert.Equal(t, 4, attempts)
	assert.NoFileExists(t, filepath.Join(root, spawnMarkerFileName))
}

// A marker whose owner is gone (a crashed starter, or a PID since reused) is
// not an in-progress start: Shutdown removes it under proxy.lock and succeeds.
func TestShutdownRemovesDeadOwnerSpawnMarker(t *testing.T) {
	root := t.TempDir()
	require.NoError(t, writeSpawnMarker(root, spawnMarker{
		Schema:      1,
		PID:         os.Getpid(),
		Birth:       "birth-token-of-an-exited-process",
		StartedUnix: time.Now().Unix(),
	}))

	require.NoError(t, Shutdown(root))
	assert.NoFileExists(t, filepath.Join(root, spawnMarkerFileName))
}

// A live starter that is slow to exec (loaded host, -race) must be waited
// out, not reported as "proxy left running" once shutdownConfirmDeadline
// elapses: the start is still making progress and will abort on the advanced
// stop epoch.
func TestShutdownWaitsForLiveStarterPastConfirmDeadline(t *testing.T) {
	runShutdownDuringHeldStart(t, shutdownConfirmDeadline+time.Second)
}
