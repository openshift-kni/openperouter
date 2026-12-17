// SPDX-License-Identifier:Apache-2.0

// Package nicdiscovery finds the SR-IOV NICs that connect two nodes.
package nicdiscovery

import (
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/openperouter/openperouter/e2etests/pkg/executor"
)

var (
	ErrNoPairs = errors.New("no connected SR-IOV NIC pair found")
	ErrBadFlag = errors.New("malformed NIC pair flag")
)

// NIC describes a candidate SR-IOV PF as observed on its node.
type NIC struct {
	Name   string // kernel interface name
	MAC    string // lowercase hardware address
	Driver string // kernel driver, e.g. "mlx5_core"; empty when unbound
	Model  string // lspci description, e.g. "Mellanox ConnectX-6 Dx"
}

// Pair is the NICs at the two ends of a link, one on each node.
type Pair struct {
	First  NIC
	Second NIC
}

// PFNames names a PF of each node. The zero value names none.
type PFNames struct {
	First  string
	Second string
}

// FindConnectedPair returns the SR-IOV NICs that connect two nodes. The
// executors run commands as root on the host of each node. When wanted is set
// it returns the pair with those names, which must be connected, so a typo
// cannot select an unusable NIC.
func FindConnectedPair(first, second executor.Executor, wanted PFNames) (Pair, error) {
	onFirst, err := probeNICs(first, second)
	if err != nil {
		return Pair{}, fmt.Errorf("probing the NICs of the first node: %w", err)
	}
	onSecond, err := probeNICs(second, first)
	if err != nil {
		return Pair{}, fmt.Errorf("probing the NICs of the second node: %w", err)
	}

	connected := connectedPairs(onFirst, onSecond)
	if len(connected) == 0 {
		return Pair{}, ErrNoPairs
	}
	if wanted == (PFNames{}) {
		return preferredPair(connected), nil
	}
	return pairWithNames(connected, wanted)
}

// ParseFlag parses a --nic-pair value, "<node>/<pf>,<node>/<pf>", which may
// list the two nodes in any order. An empty value names no PF.
func ParseFlag(value, firstNode, secondNode string) (PFNames, error) {
	if value == "" {
		return PFNames{}, nil
	}
	one, other, found := strings.Cut(value, ",")
	if !found || strings.Contains(other, ",") {
		return PFNames{}, fmt.Errorf("%w: %q: want two comma-separated <node>/<pf> sides", ErrBadFlag, value)
	}
	oneNode, onePF, err := parseSide(one)
	if err != nil {
		return PFNames{}, err
	}
	otherNode, otherPF, err := parseSide(other)
	if err != nil {
		return PFNames{}, err
	}

	if oneNode == firstNode && otherNode == secondNode {
		return PFNames{First: onePF, Second: otherPF}, nil
	}
	if oneNode == secondNode && otherNode == firstNode {
		return PFNames{First: otherPF, Second: onePF}, nil
	}
	return PFNames{}, fmt.Errorf("%w: %q: want one PF of %s and one of %s", ErrBadFlag, value, firstNode, secondNode)
}

func parseSide(side string) (string, string, error) {
	node, pf, found := strings.Cut(side, "/")
	node = strings.TrimSpace(node)
	pf = strings.TrimSpace(pf)
	if !found || node == "" || pf == "" || strings.Contains(pf, "/") {
		return "", "", fmt.Errorf("%w: %q: want <node>/<pf>", ErrBadFlag, side)
	}
	return node, pf, nil
}

// probe is a candidate PF plus the MAC that answered its ARP request for the
// peer node.
type probe struct {
	nic      NIC
	replyMAC string // empty when nobody answered
}

//go:embed probe_nics.sh
var probeNICsScript string

// probeNICs lists the spare SR-IOV NICs of the host and finds out which NIC of
// the peer, if any, is at the other end of each.
func probeNICs(host, peer executor.Executor) ([]probe, error) {
	peerIP, err := primaryIP(peer)
	if err != nil {
		return nil, fmt.Errorf("finding the IP address of its peer: %w", err)
	}
	out, err := host.Exec("bash", "-c", probeNICsScript, "probe_nics.sh", peerIP)
	if err != nil {
		return nil, err
	}
	return parseProbes(out)
}

// primaryIP returns the IPv4 address the host uses towards its default
// gateway. Listing the addresses is not enough: OVN-Kubernetes also assigns
// some that are the same on every node.
func primaryIP(host executor.Executor) (string, error) {
	// The lookup sends no packet: any address beyond the gateway will do.
	out, err := host.Exec("ip", "-json", "-4", "route", "get", "1.1.1.1")
	if err != nil {
		return "", err
	}
	var routes []struct {
		Source string `json:"prefsrc"`
	}
	if err := json.Unmarshal([]byte(out), &routes); err != nil {
		return "", fmt.Errorf("parsing the default route %q: %w", out, err)
	}
	if len(routes) == 0 || routes[0].Source == "" {
		return "", fmt.Errorf("the default route %q has no source address", out)
	}
	return routes[0].Source, nil
}

// parseProbes parses the output of probe_nics.sh.
func parseProbes(output string) ([]probe, error) {
	var probes []probe
	for line := range strings.Lines(output) {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		parsed, err := parseProbe(line)
		if err != nil {
			return nil, fmt.Errorf("malformed probe line %q: %w", line, err)
		}
		probes = append(probes, parsed)
	}
	return probes, nil
}

// parseProbe parses one "nic|mac|driver|model|replymac" line.
func parseProbe(line string) (probe, error) {
	const wantFields = 5
	fields := strings.Split(line, "|")
	if len(fields) != wantFields {
		return probe{}, fmt.Errorf("got %d fields, want %d", len(fields), wantFields)
	}
	return probe{
		nic: NIC{
			Name:   fields[0],
			MAC:    strings.ToLower(fields[1]),
			Driver: fields[2],
			Model:  fields[3],
		},
		replyMAC: strings.ToLower(fields[4]),
	}, nil
}

// connectedPairs matches the NICs of the two nodes. One answer is enough: the
// link is the same whichever side it is seen from.
func connectedPairs(onFirst, onSecond []probe) []Pair {
	var pairs []Pair
	for _, first := range onFirst {
		for _, second := range onSecond {
			if first.replyMAC == second.nic.MAC || second.replyMAC == first.nic.MAC {
				pairs = append(pairs, Pair{First: first.nic, Second: second.nic})
			}
		}
	}
	return pairs
}

// preferredPair returns the first pair of mlx5 NICs of the same model, or just
// the first pair when there is none.
func preferredPair(pairs []Pair) Pair {
	if i := slices.IndexFunc(pairs, isSameModelMlx5); i >= 0 {
		return pairs[i]
	}
	return pairs[0]
}

func isSameModelMlx5(pair Pair) bool {
	const mlx5Driver = "mlx5_core"
	return pair.First.Driver == mlx5Driver && pair.Second.Driver == mlx5Driver &&
		pair.First.Model == pair.Second.Model
}

func pairWithNames(pairs []Pair, wanted PFNames) (Pair, error) {
	available := make([]string, 0, len(pairs))
	for _, pair := range pairs {
		if pair.First.Name == wanted.First && pair.Second.Name == wanted.Second {
			return pair, nil
		}
		available = append(available, pair.First.Name+" <-> "+pair.Second.Name)
	}
	return Pair{}, fmt.Errorf("%s <-> %s does not match any connected pair, available: %s",
		wanted.First, wanted.Second, strings.Join(available, ", "))
}
