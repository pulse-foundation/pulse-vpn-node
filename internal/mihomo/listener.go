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

func preflight(v *node.VLESS, controllerPort int, owned bool) error {
	if v == nil {
		return nil
	}
	if v.Port == controllerPort {
		return errors.New("VLESS port conflicts with core controller")
	}
	if owned {
		return nil
	}
	listener, err := net.Listen("tcp", v.Address())
	if err != nil {
		return errors.New("VLESS listen address is unavailable")
	}
	return listener.Close()
}

// ownsListener checks Linux procfs inside the node container, without host mounts
// or extra capabilities. TCP reachability alone can succeed against a foreign process.
func ownsListener(ctx context.Context, pid, port int) error {
	inode, err := listenerInode(ctx, pid, port)
	if err != nil {
		return err
	}
	if inode == "" {
		return errors.New("VLESS listener is not owned by core")
	}
	return nil
}

func listenerInode(ctx context.Context, pid, port int) (string, error) {
	root := filepath.Join("/proc", strconv.Itoa(pid))
	entries, err := os.ReadDir(filepath.Join(root, "fd"))
	if err != nil {
		return "", errors.New("cannot inspect core listener ownership (Linux procfs required)")
	}
	sockets := make(map[string]bool)
	for _, entry := range entries {
		link, err := os.Readlink(filepath.Join(root, "fd", entry.Name()))
		if errors.Is(err, os.ErrNotExist) {
			continue // A descriptor may disappear during inspection.
		}
		if err != nil {
			return "", errors.New("cannot inspect core descriptors")
		}
		if strings.HasPrefix(link, "socket:[") && strings.HasSuffix(link, "]") {
			sockets[strings.TrimSuffix(strings.TrimPrefix(link, "socket:["), "]")] = true
		}
	}
	var inode string
	for _, family := range []string{"tcp", "tcp6"} {
		f, err := os.Open(filepath.Join(root, "net", family))
		if family == "tcp6" && errors.Is(err, os.ErrNotExist) {
			continue // IPv6 may be disabled.
		}
		if err != nil {
			return "", errors.New("cannot inspect core listeners")
		}
		scanner := bufio.NewScanner(f)

		for scanner.Scan() {
			if ctx.Err() != nil {
				_ = f.Close()
				return "", ctx.Err()
			}
			fields := strings.Fields(scanner.Text())
			if len(fields) >= 10 && fields[3] == "0A" && sockets[fields[9]] {
				_, value, ok := strings.Cut(fields[1], ":")
				number, err := strconv.ParseUint(value, 16, 16)
				if !ok || err != nil {
					_ = f.Close()
					return "", errors.New("invalid listener port")
				}
				if int(number) == port {
					if inode != "" {
						_ = f.Close()
						return "", errors.New("multiple VLESS listeners on the same port")
					}
					inode = fields[9]
				}
			}
		}
		_ = f.Close()
		if scanner.Err() != nil {
			return "", errors.New("cannot inspect core listeners")
		}
	}
	return inode, nil
}
