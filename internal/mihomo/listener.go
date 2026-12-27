package mihomo

import (
	"context"
	"errors"
	"net"

	"github.com/pulse-foundation/pulse-vpn-node/internal/listener"
	"github.com/pulse-foundation/pulse-vpn-node/internal/node"
)

func preflight(v *node.TCP, controllerPort int, owned bool) error {
	if v == nil {
		return nil
	}
	if v.Port == controllerPort {
		return errors.New("TCP port conflicts with core controller")
	}
	if owned {
		return nil
	}
	listener, err := net.Listen("tcp", v.Address())
	if err != nil {
		return errors.New("TCP listen address is unavailable")
	}
	return listener.Close()
}

// ownsListener checks Linux procfs inside the node container, without host mounts
// or extra capabilities. TCP reachability alone can succeed against a foreign process.
func ownsListener(ctx context.Context, pid, port int) error {
	inode, err := listener.TCP(ctx, pid, port)
	if err != nil {
		return err
	}
	if inode == "" {
		return errors.New("TCP listener is not owned by core")
	}
	return nil
}
