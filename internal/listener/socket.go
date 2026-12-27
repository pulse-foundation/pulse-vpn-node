// Package listener checks ownership of Linux sockets inside the container.
package listener

import (
	"bufio"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

func TCP(ctx context.Context, pid, port int) (string, error) {
	return socket(ctx, pid, port, "tcp", "0A")
}

func UDP(ctx context.Context, pid, port int) (string, error) {
	return socket(ctx, pid, port, "udp", "07")
}

func socket(ctx context.Context, pid, port int, protocol, state string) (string, error) {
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
	for _, family := range []string{protocol, protocol + "6"} {
		f, err := os.Open(filepath.Join(root, "net", family))
		if family == protocol+"6" && errors.Is(err, os.ErrNotExist) {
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
			if len(fields) >= 10 && fields[3] == state && sockets[fields[9]] {
				_, value, ok := strings.Cut(fields[1], ":")
				number, err := strconv.ParseUint(value, 16, 16)
				if !ok || err != nil {
					_ = f.Close()
					return "", errors.New("invalid listener port")
				}
				if int(number) == port {
					if inode != "" {
						_ = f.Close()
						return "", errors.New("multiple listeners on the same port")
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
