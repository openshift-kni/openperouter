// SPDX-License-Identifier:Apache-2.0

// Package nicdiscovery turns raw host-side probe output into a validated
// pair of connected SR-IOV NICs for the two-node bare-metal test. It is
// pure: the driver in sriov_suite runs the commands on the hosts and feeds
// it strings, which keeps the parsing, pairing and selection logic
// unit-testable without a cluster.
package nicdiscovery

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
)

// MinVFs is the minimum number of VFs each PF of the pair must support:
// VF0 is the grout trunk, VF1 the underlay, VF2-3 the pod pool.
const MinVFs = 4

// mlx5Driver NICs keep their kernel driver when used as a grout trunk, so
// they do not need the IOMMU; any other driver ends up on vfio-pci, which
// does. The SR-IOV operator only enables the IOMMU for vfio-pci policies,
// and the test's policies are netdevice.
const mlx5Driver = "mlx5_core"

// probeFields is the number of pipe-separated fields of one probe record.
const probeFields = 7

type NICFacts struct {
	NodeName string // kubernetes node name
	NICName  string // kernel interface name of the PF
	MAC      string // lowercase hardware address
	Driver   string // kernel driver, e.g. "mlx5_core"; empty when unbound
	TotalVFs int    // sriov_totalvfs
	Model    string // lspci description, e.g. "Mellanox ConnectX-6 Dx"
}

// Probe is a candidate PF plus the MAC that answered its ARP probe.
type Probe struct {
	Facts    NICFacts
	ReplyMAC string // empty when nobody answered
}

// Pair is two physically connected NICs on two different nodes. A is the
// side ordered first (A.NodeName < B.NodeName, ties broken by NICName).
type Pair struct {
	A NICFacts
	B NICFacts
}

var (
	ErrNoPairs = errors.New("no connected SR-IOV NIC pair found")
	ErrFewVFs  = errors.New("a PF of the pair supports fewer VFs than needed")
	ErrNoIOMMU = errors.New("a non-mlx5_core PF of the pair needs the IOMMU, which is off")
	ErrBadFlag = errors.New("malformed NIC pair flag")
)

// ParseProbes parses the output of the host-side probe script: one record
// per line, pipe-separated fields:
//
//	node|nic|mac|driver|totalvfs|model|replymac
//
// Blank lines and lines starting with '#' are skipped. A malformed line
// returns an error that quotes it. MACs are lowercased. Whitespace around
// fields is trimmed.
func ParseProbes(output string) ([]Probe, error) {
	var probes []Probe
	for line := range strings.Lines(output) {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		probe, err := parseProbeLine(line)
		if err != nil {
			return nil, err
		}
		probes = append(probes, probe)
	}
	return probes, nil
}

// Pairs returns the connected pairs in probes: a probe whose ReplyMAC equals
// the MAC of another candidate located on a DIFFERENT node. Each physical
// pair appears exactly once even though both sides usually see it, and
// same-node matches are ignored. The result is sorted deterministically
// (by A.NodeName, A.NICName, B.NodeName, B.NICName).
func Pairs(probes []Probe) []Pair {
	// Linux answers ARP on whichever NIC received the request, even when the
	// address belongs to another interface, so a reply MAC identifies one NIC
	// on the peer node.
	factsByMAC := make(map[string]NICFacts, len(probes))
	for _, probe := range probes {
		factsByMAC[probe.Facts.MAC] = probe.Facts
	}

	seen := make(map[peerKey]struct{}, len(probes))
	var pairs []Pair
	for _, probe := range probes {
		if probe.ReplyMAC == "" {
			continue
		}
		remote, ok := factsByMAC[probe.ReplyMAC]
		if !ok {
			// Answered by a NIC the probe script did not list.
			continue
		}
		if remote.NodeName == probe.Facts.NodeName {
			continue
		}
		pair := normalizedPair(probe.Facts, remote)
		key := peerKeyFor(pair)
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		pairs = append(pairs, pair)
	}

	slices.SortFunc(pairs, func(a, b Pair) int {
		return cmp.Or(
			strings.Compare(a.A.NodeName, b.A.NodeName),
			strings.Compare(a.A.NICName, b.A.NICName),
			strings.Compare(a.B.NodeName, b.B.NodeName),
			strings.Compare(a.B.NICName, b.B.NICName),
		)
	})
	return pairs
}

// Select picks the pair to use: the first pair whose NICs are both
// mlx5_core with the same Model on both ends, otherwise the first pair
// (pairs is expected pre-sorted by Pairs). Returns ErrNoPairs when empty.
func Select(pairs []Pair) (Pair, error) {
	if len(pairs) == 0 {
		return Pair{}, ErrNoPairs
	}
	for _, pair := range pairs {
		if isSameModelMlx5(pair) {
			return pair, nil
		}
	}
	return pairs[0], nil
}

// Validate returns an error when the pair cannot carry the test: fewer than
// MinVFs TotalVFs on either side (ErrFewVFs), or a non-mlx5_core NIC on a
// node whose IOMMU is off (ErrNoIOMMU). Errors wrap the sentinels with
// context about which side failed.
func Validate(pair Pair, iommuByNode map[string]bool) error {
	if err := validateSide(pair.A, iommuByNode); err != nil {
		return err
	}
	return validateSide(pair.B, iommuByNode)
}

// ParseFlag parses a --nic-pair value "<node>/<pf>,<node>/<pf>" into a Pair
// carrying only NodeName and NICName per side (facts are enriched later by
// matching against discovered probes). ErrBadFlag on malformed input.
func ParseFlag(value string) (Pair, error) {
	sides := strings.Split(value, ",")
	if len(sides) != 2 {
		return Pair{}, fmt.Errorf("%w: %q: want two comma-separated <node>/<pf> sides", ErrBadFlag, value)
	}
	first, err := parseFlagSide(sides[0])
	if err != nil {
		return Pair{}, err
	}
	second, err := parseFlagSide(sides[1])
	if err != nil {
		return Pair{}, err
	}
	return normalizedPair(first, second), nil
}

func parseProbeLine(line string) (Probe, error) {
	fields := strings.Split(line, "|")
	if len(fields) != probeFields {
		return Probe{}, fmt.Errorf("malformed probe line %q: got %d fields, want %d",
			line, len(fields), probeFields)
	}
	for i := range fields {
		fields[i] = strings.TrimSpace(fields[i])
	}
	totalVFs, err := strconv.Atoi(fields[4])
	if err != nil {
		return Probe{}, fmt.Errorf("malformed probe line %q: %w", line, err)
	}
	return Probe{
		Facts: NICFacts{
			NodeName: fields[0],
			NICName:  fields[1],
			MAC:      strings.ToLower(fields[2]),
			Driver:   fields[3],
			TotalVFs: totalVFs,
			Model:    fields[5],
		},
		ReplyMAC: strings.ToLower(fields[6]),
	}, nil
}

// normalizedPair orders the two sides so the pair compares and deduplicates
// consistently regardless of which side happened to probe.
func normalizedPair(local, remote NICFacts) Pair {
	if local.NodeName < remote.NodeName ||
		(local.NodeName == remote.NodeName && local.NICName < remote.NICName) {
		return Pair{A: local, B: remote}
	}
	return Pair{A: remote, B: local}
}

func isSameModelMlx5(pair Pair) bool {
	return pair.A.Driver == mlx5Driver && pair.B.Driver == mlx5Driver &&
		pair.A.Model == pair.B.Model
}

func validateSide(facts NICFacts, iommuByNode map[string]bool) error {
	if facts.TotalVFs < MinVFs {
		return fmt.Errorf("%w: %s on %s allows %d VFs, %d needed",
			ErrFewVFs, facts.NICName, facts.NodeName, facts.TotalVFs, MinVFs)
	}
	if facts.Driver == mlx5Driver {
		return nil
	}
	if !iommuByNode[facts.NodeName] {
		return fmt.Errorf("%w: %s on %s uses driver %q",
			ErrNoIOMMU, facts.NICName, facts.NodeName, facts.Driver)
	}
	return nil
}

func parseFlagSide(side string) (NICFacts, error) {
	node, nic, found := strings.Cut(side, "/")
	node = strings.TrimSpace(node)
	nic = strings.TrimSpace(nic)
	if !found || node == "" || nic == "" || strings.Contains(nic, "/") {
		return NICFacts{}, fmt.Errorf("%w: %q: want <node>/<pf>", ErrBadFlag, side)
	}
	return NICFacts{NodeName: node, NICName: nic}, nil
}

// peerKey identifies a pair by its normalized endpoints, so a pair seen from
// both sides counts once.
type peerKey struct {
	nodeA, nicA, nodeB, nicB string
}

func peerKeyFor(pair Pair) peerKey {
	return peerKey{
		nodeA: pair.A.NodeName,
		nicA:  pair.A.NICName,
		nodeB: pair.B.NodeName,
		nicB:  pair.B.NICName,
	}
}
