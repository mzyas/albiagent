package server

import (
	"errors"
	"fmt"
	"net"
	"slices"
)

// blockedPorts are the "bad ports" of the Fetch standard (https://fetch.spec.whatwg.org/#port-blocking),
// in ascending order: fetch and browsers refuse to connect to them, whatever listens there.
// @albiagent/core has the same list.
var blockedPorts = []int{
	1, 7, 9, 11, 13, 15, 17, 19, 20, 21, 22, 23, 25, 37, 42, 43, 53, 69, 77, 79, 87, 95, 101, 102, 103, 104, 109, 110,
	111, 113, 115, 117, 119, 123, 135, 137, 139, 143, 161, 179, 389, 427, 465, 512, 513, 514, 515, 526, 530, 531, 532,
	540, 548, 554, 556, 563, 587, 601, 636, 989, 990, 993, 995, 1719, 1720, 1723, 2049, 3659, 4045, 4190, 5060, 5061,
	6000, 6566, 6665, 6666, 6667, 6668, 6669, 6679, 6697, 10080,
}

func isBlockedPort(port int) bool {
	_, found := slices.BinarySearch(blockedPorts, port)
	return found
}

// netListen is net.Listen; tests replace it.
var netListen = net.Listen

// listenLoopback listens on 127.0.0.1. A port asked for by number is used as it is. Port 0 is any free
// port the panel can be opened on: where the range of ephemeral ports starts low (it can on Windows),
// the system offers blocked ones too.
func listenLoopback(port int) (net.Listener, error) {
	// Blocked ports are held until there is a usable one, so that the system cannot offer them again.
	var passedOver []net.Listener
	defer func() {
		for _, ln := range passedOver {
			_ = ln.Close()
		}
	}()
	for range len(blockedPorts) + 1 {
		ln, err := netListen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
		if err != nil || port != 0 || !isBlockedPort(ln.Addr().(*net.TCPAddr).Port) {
			return ln, err
		}
		passedOver = append(passedOver, ln)
	}
	return nil, errors.New("The system only offered ports that fetch and browsers refuse.")
}
