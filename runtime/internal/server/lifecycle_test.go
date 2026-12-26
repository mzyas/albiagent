package server

import (
	"context"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/mzyas/albiagent/runtime/internal/provider"
	"github.com/mzyas/albiagent/runtime/internal/store"
	"github.com/mzyas/albiagent/runtime/internal/types"
)

// heldManager is a manager whose first session build stops in the middle: entered is closed when it
// gets there and it goes on once release is closed.
type heldManager struct {
	*SessionManager
	store            *store.SessionStore
	root             string
	entered, release chan struct{}
}

func newHeldManager(t *testing.T, root string, ss *store.SessionStore) *heldManager {
	t.Helper()
	h := &heldManager{store: ss, root: root, entered: make(chan struct{}), release: make(chan struct{})}
	scripted := provider.NewScriptedProvider(nil, "mock")
	var first sync.Once
	h.SessionManager = NewSessionManager(ManagerOptions{
		Registry: provider.NewRegistry().Register("mock", func() types.Provider {
			first.Do(func() {
				close(h.entered)
				<-h.release
			})
			return scripted
		}),
		Store:          ss,
		Provider:       "mock",
		DefaultFolders: []string{root},
	})
	return h
}

// savedSession leaves one session with a conversation in a new store.
func savedSession(t *testing.T) (root string, ss *store.SessionStore, id string) {
	t.Helper()
	root = t.TempDir()
	ss = store.NewSessionStore(filepath.Join(root, "sessions"))
	mgr := NewSessionManager(ManagerOptions{
		Registry:       makeServerScriptedRegistry(provider.NewScriptedProvider([]provider.ScriptStep{{Text: "reply"}}, "mock")),
		Store:          ss,
		Provider:       "mock",
		DefaultFolders: []string{root},
	})
	managed, err := mgr.Create(context.Background(), CreateSessionOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := managed.Session.Send(context.Background(), "hi"); err != nil {
		t.Fatal(err)
	}
	if err := mgr.Dispose(context.Background()); err != nil {
		t.Fatal(err)
	}
	return root, ss, managed.ID
}

// returnsEarly reports whether done is ready while the held build has not been released.
func returnsEarly(done <-chan error) (bool, error) {
	select {
	case err := <-done:
		return true, err
	case <-time.After(100 * time.Millisecond):
		return false, nil
	}
}

func TestASessionDeletedWhileItIsBeingOpenedStaysDeleted(t *testing.T) {
	root, ss, id := savedSession(t)
	mgr := newHeldManager(t, root, ss)
	defer mgr.Dispose(context.Background())

	opened := make(chan error, 1)
	go func() {
		_, err := mgr.Open(context.Background(), id, OpenOverrides{})
		opened <- err
	}()
	<-mgr.entered
	deleted := make(chan error, 1)
	go func() { deleted <- mgr.Delete(context.Background(), id) }()
	early, err := returnsEarly(deleted)
	close(mgr.release)
	<-opened
	if !early {
		err = <-deleted
	}
	if err != nil {
		t.Fatal(err)
	}

	if mgr.Get(id) != nil {
		t.Error("the deleted session is live again")
	}
	list, err := ss.List(store.ListFilter{})
	if err != nil || len(list) != 0 {
		t.Errorf("the deleted session is still saved: %+v, %v", list, err)
	}
	if _, err := mgr.Open(context.Background(), id, OpenOverrides{}); err == nil {
		t.Error("the deleted session can be opened again")
	}
}

func TestDisposeLeavesNoSessionBehind(t *testing.T) {
	root, ss, id := savedSession(t)
	mgr := newHeldManager(t, root, ss)

	created := make(chan error, 1)
	go func() {
		_, err := mgr.Create(context.Background(), CreateSessionOptions{})
		created <- err
	}()
	<-mgr.entered
	disposed := make(chan error, 1)
	go func() { disposed <- mgr.Dispose(context.Background()) }()
	early, err := returnsEarly(disposed)
	close(mgr.release)
	createErr := <-created
	if early {
		t.Error("Dispose returned while a session was still being built")
	} else {
		err = <-disposed
	}
	if err != nil {
		t.Fatal(err)
	}

	if createErr == nil {
		t.Error("a session was handed out by a manager that was shutting down")
	}
	if _, err := mgr.Create(context.Background(), CreateSessionOptions{}); err == nil {
		t.Error("a disposed manager created a session")
	}
	if _, err := mgr.Open(context.Background(), id, OpenOverrides{}); err == nil {
		t.Error("a disposed manager opened a session")
	}
	if err := mgr.Delete(context.Background(), id); err == nil {
		t.Error("a disposed manager deleted a session")
	}
	if left := mgr.Sessions(); len(left) != 0 {
		t.Errorf("%d sessions are still live after Dispose", len(left))
	}
	list, err := ss.List(store.ListFilter{})
	if err != nil || len(list) != 1 {
		t.Errorf("expected only the session saved before, got %+v, %v", list, err)
	}
}

func TestSummarizeKeepsTitleAfterRollbackToRoot(t *testing.T) {
	ctx := t.Context()
	mgr := NewSessionManager(ManagerOptions{
		Registry:       makeServerScriptedRegistry(provider.NewScriptedProvider([]provider.ScriptStep{{Text: "first reply"}, {Text: "second reply"}}, "mock")),
		Provider:       "mock",
		DefaultFolders: []string{t.TempDir()},
	})
	defer func() { _ = mgr.Dispose(ctx) }()

	ms, err := mgr.Create(ctx, CreateSessionOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := ms.Session.Send(ctx, "alpha question"); err != nil {
		t.Fatal(err)
	}
	if got := mgr.Summarize(ms).Title; got != "alpha question" {
		t.Fatalf("before rollback: Title = %q, want %q", got, "alpha question")
	}

	if _, err := mgr.Rollback(ctx, ms.ID, RollbackSessionOptions{
		Scope: types.RollbackConversation,
	}); err != nil {
		t.Fatal(err)
	}
	if got := len(ms.Session.History()); got != 0 {
		t.Fatalf("expected empty active history after rollback to root, got %d", got)
	}
	if got := mgr.Summarize(ms).Title; got != "alpha question" {
		t.Errorf("after rollback to root: Summarize Title = %q, want %q", got, "alpha question")
	}
	listed, err := mgr.List()
	if err != nil || len(listed.Sessions) != 1 || listed.Sessions[0].Title != "alpha question" {
		t.Errorf("after rollback to root: List = %+v, %v", listed.Sessions, err)
	}

	if err := ms.Session.Send(ctx, "later question"); err != nil {
		t.Fatal(err)
	}
	if got := mgr.Summarize(ms).Title; got != "alpha question" {
		t.Errorf("after later Send: Summarize Title = %q, want %q", got, "alpha question")
	}
	if err := ms.Session.Clear(); err != nil {
		t.Fatal(err)
	}
	if got := mgr.Summarize(ms).Title; got != "alpha question" {
		t.Errorf("after Clear: Summarize Title = %q, want %q", got, "alpha question")
	}
}
