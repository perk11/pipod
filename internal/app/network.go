package app

import (
	"context"
	"fmt"

	"github.com/perk11/pipod/internal/layout"
)

// noNetNetwork is the Docker network shared by all --no-network containers.
const noNetNetwork = "pipod-no-net"

// isolatedNetwork returns the network and host entries for a --no-network
// container, creating the network if needed.
//
// The network is an --internal bridge, which is what actually blocks egress (a
// masquerade-disabled network does not on every host). The host stays reachable
// by pointing the host alias at this network's own on-link gateway. Docker's
// `host-gateway` can't be used for that: it resolves to docker0, which is
// off-subnet for an internal network and so unreachable.
func (a *App) isolatedNetwork(ctx context.Context) (network string, addHosts []string, err error) {
	if err := a.ensureNoNetNetwork(ctx); err != nil {
		return "", nil, err
	}
	n, _, err := a.Docker.InspectNetwork(ctx, noNetNetwork)
	if err != nil {
		return "", nil, err
	}
	gateway := "host-gateway"
	if n.Gateway != "" {
		gateway = n.Gateway
	}
	return noNetNetwork, []string{layout.HostAlias + ":" + gateway}, nil
}

func (a *App) ensureNoNetNetwork(ctx context.Context) error {
	n, exists, err := a.Docker.InspectNetwork(ctx, noNetNetwork)
	if err != nil {
		return err
	}
	if exists {
		if n.Internal {
			return nil
		}
		// A same-named network that isn't internal is a stale earlier attempt.
		// It can only be replaced once no container is attached to it.
		if a.Docker.RemoveNetwork(ctx, noNetNetwork) != nil {
			return fmt.Errorf("'%s' exists with the wrong config and can't be removed (a container is still attached).\n"+
				"       Run 'pipod -r -nn' to recreate the container first.", noNetNetwork)
		}
	}
	a.say("Creating no-Internet network %s", noNetNetwork)
	if err := a.Docker.CreateInternalNetwork(ctx, a.Stderr, noNetNetwork); err != nil {
		return fmt.Errorf("creating network %s: %w", noNetNetwork, err)
	}
	return nil
}

// The probes run under node because every agent image ships it.
const probeInternet = `
  const s = require("net").connect(443, "1.1.1.1");
  s.setTimeout(2000);
  s.on("connect",  () => process.exit(0));
  s.on("error",    () => process.exit(1));
  s.on("timeout",  () => { s.destroy(); process.exit(1); });
`

// A refused connection on a closed port means the host's network stack
// answered, i.e. the host is reachable. Only a timeout means it isn't.
const probeHost = `
  const s = require("net").connect(9, "` + layout.HostAlias + `");
  s.setTimeout(2000);
  s.on("connect",  () => process.exit(0));
  s.on("error",  e => process.exit((e.code==="ECONNREFUSED"||e.code==="EACCES"||e.code==="ECONNRESET") ? 0 : 1));
  s.on("timeout",  () => { s.destroy(); process.exit(1); });
`

// reportIsolation verifies that a --no-network container really is cut off
// from the Internet and can still reach the host, rather than trusting that it
// is attached to the right network.
func (a *App) reportIsolation(ctx context.Context, name string) {
	fix := func() {
		fmt.Fprintf(a.Stderr, "         docker network rm %s && pipod -r -nn\n", noNetNetwork)
	}
	internet := a.Docker.ExecQuiet(ctx, name, "node", "-e", probeInternet)
	host := internet || a.Docker.ExecQuiet(ctx, name, "node", "-e", probeHost)
	// A probe cut short by a signal fails like one that got no answer, and
	// says nothing about the network.
	if ctx.Err() != nil {
		return
	}
	switch {
	case internet:
		a.warn("--no-network is set but %s can still reach the Internet.", name)
		a.warn("egress isn't blocked — recreate the network with:")
		fix()
	case !host:
		a.warn("--no-network is set but %s can't reach the host (%s).", name, layout.HostAlias)
		a.warn("the host should still be reachable — recreate the network with:")
		fix()
	default:
		a.say("Network: isolated (%s) — host reachable, no Internet.", noNetNetwork)
	}
}
