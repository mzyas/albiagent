package server

import (
	"context"
	"fmt"
	"net"
	"slices"
	"strings"
	"testing"

	"github.com/mzyas/albiagent/runtime/internal/provider"
)

// listenOnBlockedPort listens on one of the ports browsers refuse that nothing on this machine holds.
func listenOnBlockedPort(t *testing.T) (net.Listener, int) {
	t.Helper()
	for _, port := range []int{6665, 6666, 6667, 6668, 6669, 6679, 6697, 10080} {
		ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
		if err == nil {
			t.Cleanup(func() { _ = ln.Close() })
			return ln, port
		}
	}
	t.Fatal("every blocked port tried is taken")
	return nil, 0
}

// startPanelOn starts a panel server whose new sessions work in cwd.
func startPanelOn(t *testing.T, port int, cwd string) *PanelServer {
	t.Helper()
	mgr := NewSessionManager(ManagerOptions{Registry: provider.NewRegistry(), DefaultFolders: []string{cwd}})
	t.Cleanup(func() { _ = mgr.Dispose(context.Background()) })
	srv, err := StartPanelServer(mgr, PanelServerOptions{Port: port})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srv.Close(context.Background()) })
	return srv
}

func portOf(t *testing.T, srv *PanelServer) int {
	t.Helper()
	return srv.listener.Addr().(*net.TCPAddr).Port
}

func TestPanelServerNeverTakesAFreePortBrowsersRefuse(t *testing.T) {
	offered, blocked := listenOnBlockedPort(t)
	listen := netListen
	t.Cleanup(func() { netListen = listen })
	// The system hands out that port first, as it can where its range of ephemeral ports starts low.
	calls := 0
	netListen = func(network, address string) (net.Listener, error) {
		calls++
		if calls == 1 && strings.HasSuffix(address, ":0") {
			return offered, nil
		}
		return listen(network, address)
	}

	srv := startPanelOn(t, 0, t.TempDir())
	if got := portOf(t, srv); got == blocked || got == 0 {
		t.Fatalf("the panel is served on port %d", got)
	}
	if calls != 2 {
		t.Fatalf("expected a second try, got %d calls", calls)
	}
	// The port that was passed over is given back.
	again, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", blocked))
	if err != nil {
		t.Fatalf("port %d is still held: %v", blocked, err)
	}
	_ = again.Close()
}

func TestPanelServerKeepsAPortAskedForByNumber(t *testing.T) {
	ln, blocked := listenOnBlockedPort(t)
	_ = ln.Close()
	if got := portOf(t, startPanelOn(t, blocked, t.TempDir())); got != blocked {
		t.Fatalf("asked for port %d, got %d", blocked, got)
	}
}

// isBlockedPort binary-searches the list, so the list must stay sorted and free of repeats.
func TestBlockedPortsAreSortedAndKnown(t *testing.T) {
	if !slices.IsSorted(blockedPorts) {
		t.Fatalf("blockedPorts is not in ascending order: %v", blockedPorts)
	}
	if got := slices.Compact(slices.Clone(blockedPorts)); len(got) != len(blockedPorts) {
		t.Fatalf("blockedPorts has repeated entries: %v", blockedPorts)
	}
	for _, port := range []int{1, 22, 25, 6000, 6667, 10080} {
		if !isBlockedPort(port) {
			t.Errorf("port %d should be blocked", port)
		}
	}
	for _, port := range []int{0, 80, 443, 3000, 8080, 65535} {
		if isBlockedPort(port) {
			t.Errorf("port %d should not be blocked", port)
		}
	}
}
