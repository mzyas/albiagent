package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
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

func startPanelOn(t *testing.T, port int) *PanelServer {
	t.Helper()
	mgr := NewSessionManager(ManagerOptions{Registry: provider.NewRegistry(), Cwd: t.TempDir()})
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

	srv := startPanelOn(t, 0)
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
	if got := portOf(t, startPanelOn(t, blocked)); got != blocked {
		t.Fatalf("asked for port %d, got %d", blocked, got)
	}
}

// The two runtimes avoid the same ports.
func TestBlockedPortsMatchTheTypeScriptKernel(t *testing.T) {
	coreDist := filepath.Join("..", "..", "..", "packages", "core", "dist", "index.js")
	if _, err := os.Stat(coreDist); err != nil {
		t.Skip("packages/core is not built")
	}
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node not found")
	}
	script := fmt.Sprintf(`
import { isFetchBlockedPort } from %q;
console.log(JSON.stringify(Array.from({ length: 65536 }, (_, port) => port).filter(isFetchBlockedPort)));
`, filepath.ToSlash(coreDist))
	out, err := exec.Command("node", "--input-type=module", "-e", script).CombinedOutput()
	if err != nil {
		t.Fatalf("node failed: %v\n%s", err, out)
	}
	var want []int
	if err := json.Unmarshal(out, &want); err != nil {
		t.Fatalf("unexpected output %q: %v", out, err)
	}
	var got []int
	for port := range 65536 {
		if isBlockedPort(port) {
			got = append(got, port)
		}
	}
	if !slices.Equal(got, want) {
		t.Fatalf("blocked ports differ:\n  go %v\n  ts %v", got, want)
	}
}
