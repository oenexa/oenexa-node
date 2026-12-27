package p2p

import (
	"fmt"
	"net"
	"strconv"
	"strings"
	"time"

	"github.com/libp2p/go-libp2p"
	"github.com/libp2p/go-libp2p/core/peer"
	"github.com/libp2p/go-libp2p/p2p/net/connmgr"
	ma "github.com/multiformats/go-multiaddr"
)

func newP2PConnManager(maxPeers int) (*connmgr.BasicConnMgr, error) {
	lowWater, highWater := 50, 200
	if maxPeers > 0 {
		highWater = maxPeers
		lowWater = maxPeers / 2
		if lowWater < 1 {
			lowWater = 1
		}
		if highWater <= lowWater {
			highWater = lowWater + 1
		}
	}
	return connmgr.NewConnManager(lowWater, highWater, connmgr.WithGracePeriod(time.Minute))
}

// NodeOptions configures listener port, advertised WAN address, NAT/relay, and Kademlia DHT options.
type NodeOptions struct {
	ListenPort           int
	ExternalAddr         string
	EnableNAT            bool
	StaticRelays         []string
	EnableDHT            bool
	DHTMode              string
	DHTProtocolPrefix    string
	DHTRendezvous        string
	DHTBootstrapPeers    []string
	DHTDiscoveryInterval time.Duration
	MaxPeers             int
}

func parseExternalMultiaddr(externalAddr string, fallbackPort int) (ma.Multiaddr, error) {
	raw := strings.TrimSpace(externalAddr)
	if raw == "" {
		return nil, nil
	}
	if strings.HasPrefix(raw, "/") {
		return ma.NewMultiaddr(raw)
	}

	host := raw
	port := fallbackPort
	if h, pStr, err := net.SplitHostPort(raw); err == nil {
		host = h
		if p, pErr := strconv.Atoi(pStr); pErr == nil && p > 0 {
			port = p
		}
	}
	host = strings.Trim(host, "[]")
	if host == "" {
		return nil, fmt.Errorf("empty external host in %q", externalAddr)
	}
	if port <= 0 {
		port = 8765
	}

	proto := "dns4"
	if ip := net.ParseIP(host); ip != nil {
		if ip.To4() != nil {
			proto = "ip4"
		} else {
			proto = "ip6"
		}
	}
	return ma.NewMultiaddr(fmt.Sprintf("/%s/%s/tcp/%d", proto, host, port))
}

func parseRelayAddrs(relays []string) ([]peer.AddrInfo, error) {
	var maddrs []ma.Multiaddr
	for _, r := range relays {
		trimmed := strings.TrimSpace(r)
		if trimmed == "" {
			continue
		}
		m, err := ma.NewMultiaddr(trimmed)
		if err != nil {
			return nil, fmt.Errorf("invalid static relay multiaddr %q: %w", trimmed, err)
		}
		maddrs = append(maddrs, m)
	}
	if len(maddrs) == 0 {
		return nil, nil
	}
	infos, err := peer.AddrInfosFromP2pAddrs(maddrs...)
	if err != nil {
		return nil, fmt.Errorf("parse static relay peers: %w", err)
	}
	return infos, nil
}

func buildWANLibp2pOptions(opts NodeOptions, loopbackOnly bool) ([]libp2p.Option, error) {
	if loopbackOnly {
		return nil, nil
	}
	var libOpts []libp2p.Option
	if extMA, err := parseExternalMultiaddr(opts.ExternalAddr, opts.ListenPort); err != nil {
		return nil, err
	} else if extMA != nil {
		libOpts = append(libOpts, libp2p.AddrsFactory(func(addrs []ma.Multiaddr) []ma.Multiaddr {
			for _, a := range addrs {
				if a.Equal(extMA) {
					return addrs
				}
			}
			return append([]ma.Multiaddr{extMA}, addrs...)
		}))
	}

	if opts.EnableNAT {
		libOpts = append(libOpts,
			libp2p.NATPortMap(),
			libp2p.EnableNATService(),
			libp2p.EnableHolePunching(),
		)
		if relayInfos, err := parseRelayAddrs(opts.StaticRelays); err != nil {
			return nil, err
		} else if len(relayInfos) > 0 {
			libOpts = append(libOpts, libp2p.EnableAutoRelayWithStaticRelays(relayInfos))
		}
	}
	return libOpts, nil
}
