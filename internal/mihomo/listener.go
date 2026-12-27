package mihomo

import (
	"bufio"
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/pulse-foundation/pulse-vpn-node/internal/node"
)

// activeListeners returns only sockets required by this topology.
func activeListeners(v *node.VLESS) []node.VLESS {
	if v == nil {
		return nil
	}
	listeners := []node.VLESS{*v}
	if x := v.XHTTP; x != nil && x.Enabled {
		listeners = append(listeners, node.VLESS{Listen: v.Listen, Port: x.ListenPort})
	}
	return listeners
}

func preflight(v *node.VLESS, controllerPort int, owned map[int]bool) error {
	for _, l := range activeListeners(v) {
		if l.Port == controllerPort {
			return errors.New("VLESS port conflicts with core controller")
		}
		if owned[l.Port] {
			continue
		}
		listener, err := net.Listen("tcp", l.Address())
		if err != nil {
			return errors.New("VLESS listen address is unavailable")
		}
		_ = listener.Close()
	}
	return nil
}

// ownsListener checks Linux procfs inside the node container, without host mounts
// or extra capabilities. TCP reachability alone can succeed against a foreign process.
func ownsListener(ctx context.Context, pid, port int) error {
	ports, err := ownedListeners(ctx, pid)
	if err != nil {
		return err
	}
	if !ports[port] {
		return errors.New("VLESS listener is not owned by core")
	}
	return nil
}

func ownedListeners(ctx context.Context, pid int) (map[int]bool, error) {
	root := filepath.Join("/proc", strconv.Itoa(pid))
	entries, err := os.ReadDir(filepath.Join(root, "fd"))
	if err != nil {
		return nil, errors.New("cannot inspect core listener ownership (Linux procfs required)")
	}
	sockets := make(map[string]bool)
	for _, entry := range entries {
		link, err := os.Readlink(filepath.Join(root, "fd", entry.Name()))
		if errors.Is(err, os.ErrNotExist) {
			continue // A descriptor may disappear during inspection.
		}
		if err != nil {
			return nil, errors.New("cannot inspect core descriptors")
		}
		if strings.HasPrefix(link, "socket:[") && strings.HasSuffix(link, "]") {
			sockets[strings.TrimSuffix(strings.TrimPrefix(link, "socket:["), "]")] = true
		}
	}
	ports := map[int]bool{}
	for _, family := range []string{"tcp", "tcp6"} {
		f, err := os.Open(filepath.Join(root, "net", family))
		if family == "tcp6" && errors.Is(err, os.ErrNotExist) {
			continue // IPv6 may be disabled.
		}
		if err != nil {
			return nil, errors.New("cannot inspect core listeners")
		}
		scanner := bufio.NewScanner(f)

		for scanner.Scan() {
			if ctx.Err() != nil {
				_ = f.Close()
				return nil, ctx.Err()
			}
			fields := strings.Fields(scanner.Text())
			if len(fields) >= 10 && fields[3] == "0A" && sockets[fields[9]] {
				_, value, ok := strings.Cut(fields[1], ":")
				port, err := strconv.ParseUint(value, 16, 16)
				if !ok || err != nil {
					_ = f.Close()
					return nil, errors.New("invalid listener port")
				}
				ports[int(port)] = true
			}
		}
		_ = f.Close()
		if scanner.Err() != nil {
			return nil, errors.New("cannot inspect core listeners")
		}
	}
	return ports, nil
}
