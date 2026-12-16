// SPDX-License-Identifier:Apache-2.0

// Package nicdiscovery finds the pair of connected SR-IOV NICs that a
// two-node bare-metal test runs on. Discover is the single entry point: it
// probes the hosts through the injected executor factory, pairs and selects
// the results, and validates the chosen pair. The parsing, pairing and
// selection steps are unexported and unit-tested directly.
package nicdiscovery

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/openperouter/openperouter/e2etests/pkg/executor"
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

// Worker identifies one of the two nodes the pair is searched between.
type Worker struct {
	Name       string
	InternalIP string
}

// NICFacts describes one candidate SR-IOV PF as observed on its node.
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

// Discover returns the connected SR-IOV NIC pair between the two workers,
// validated for the test's needs. With an empty flagValue the pair is picked
// automatically; otherwise flagValue ("<node>/<pf>,<node>/<pf>") selects one
// of the connected pairs. It fails when no usable pair exists: whoever runs
// the test expects it to run. execForNode runs commands as root on a
// worker's host.
func Discover(workers []Worker, execForNode func(node string) executor.Executor, flagValue string) (Pair, error) {
	if len(workers) != 2 {
		return Pair{}, fmt.Errorf("the NIC discovery needs exactly two workers, got %d", len(workers))
	}

	var probes []Probe
	iommuByNode := map[string]bool{}
	for i, worker := range workers {
		peer := workers[1-i]
		nodeProbes, err := probeNode(execForNode(worker.Name), worker, peer)
		if err != nil {
			return Pair{}, err
		}
		probes = append(probes, nodeProbes...)

		iommu, err := iommuOn(execForNode(worker.Name))
		if err != nil {
			return Pair{}, err
		}
		iommuByNode[worker.Name] = iommu
	}

	pair, err := choosePair(flagValue, pairs(probes))
	if err != nil {
		return Pair{}, err
	}
	if err := validate(pair, iommuByNode); err != nil {
		return Pair{}, err
	}
	return pair, nil
}

// probeScript lists the spare SR-IOV NICs of a node and ARP-probes each of
// them towards the peer worker. It runs as `bash -c <script> <worker> <peerIP>`,
// so $0 is the worker name and $1 the peer IP, and prints one line per
// candidate: node|nic|mac|driver|totalvfs|model|replymac
//
// Candidates must support SR-IOV, must not be enslaved (the cluster network
// uses the ones that have a master) and must have a link. `arping -D` asks
// from 0.0.0.0, so nothing is configured on the nodes: Linux answers ARP on
// whichever NIC received the request, so the MAC in the reply identifies the
// NIC at the other end. arping -D exits NONZERO when it does get a reply,
// hence the `|| true`.
const probeScript = `
for dev in /sys/class/net/*; do
  [ -e "$dev/device/sriov_totalvfs" ] || continue
  [ -e "$dev/master" ] && continue
  [ "$(cat "$dev/carrier" 2>/dev/null)" = 1 ] || continue
  nic=${dev##*/}
  mac=$(cat "$dev/address")
  driver=$(basename "$(readlink "$dev/device/driver")" 2>/dev/null)
  totalvfs=$(cat "$dev/device/sriov_totalvfs")
  pci=$(basename "$(readlink "$dev/device")")
  model=$(lspci -s "$pci" 2>/dev/null | sed 's/.* controller: //; s/ (rev .*//')
  reply=""
  out=$(arping -D -c 3 -w 3 -I "$nic" "$1" 2>/dev/null) || true
  reply=$(printf '%s' "$out" | grep -oP 'reply from .*\[\K[^]]+' | head -1)
  printf '%s|%s|%s|%s|%s|%s|%s\n' "$0" "$nic" "$mac" "$driver" "$totalvfs" "$model" "$reply"
done
`

// probeNode runs probeScript on the worker's host and parses its output.
func probeNode(exec executor.Executor, worker, peer Worker) ([]Probe, error) {
	out, err := exec.Exec("bash", "-c", probeScript, worker.Name, peer.InternalIP)
	if err != nil {
		return nil, fmt.Errorf("probing the NICs of node %s: %w", worker.Name, err)
	}
	parsed, err := parseProbes(out)
	if err != nil {
		return nil, fmt.Errorf("parsing the probe output of node %s: %w", worker.Name, err)
	}
	return parsed, nil
}

// iommuOn reports whether the node has IOMMU groups. NICs that are not
// mlx5_core are bound to vfio-pci by the SR-IOV daemon, which needs the
// IOMMU.
func iommuOn(exec executor.Executor) (bool, error) {
	out, err := exec.Exec("bash", "-c", `ls /sys/class/iommu 2>/dev/null || true`)
	if err != nil {
		return false, fmt.Errorf("listing /sys/class/iommu: %w", err)
	}
	return strings.TrimSpace(out) != "", nil
}

// choosePair picks the pair to use: the one named by flagValue when set,
// otherwise the automatic selection. The flag must match a connected pair,
// so a typo cannot select an unusable or disconnected NIC.
func choosePair(flagValue string, connected []Pair) (Pair, error) {
	if flagValue == "" {
		return selectPair(connected)
	}
	wanted, err := parseFlag(flagValue)
	if err != nil {
		return Pair{}, err
	}
	for _, pair := range connected {
		if pairMatchesFlag(pair, wanted) {
			return pair, nil
		}
	}
	return Pair{}, fmt.Errorf("--nic-pair %q does not match any connected pair, available: %s",
		flagValue, describePairs(connected))
}

// selectPair picks the first pair whose NICs are both mlx5_core with the
// same Model on both ends, otherwise the first pair (pairs is expected
// pre-sorted by pairs). Returns ErrNoPairs when empty.
func selectPair(pairs []Pair) (Pair, error) {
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

// pairMatchesFlag reports whether the pair covers the two <node>/<pf> sides
// named by the flag, in either orientation.
func pairMatchesFlag(pair, wanted Pair) bool {
	for _, side := range [][2]NICFacts{{pair.A, pair.B}, {pair.B, pair.A}} {
		if side[0].NodeName == wanted.A.NodeName && side[0].NICName == wanted.A.NICName &&
			side[1].NodeName == wanted.B.NodeName && side[1].NICName == wanted.B.NICName {
			return true
		}
	}
	return false
}

func describePairs(pairs []Pair) string {
	var res []string
	for _, p := range pairs {
		res = append(res, fmt.Sprintf("%s/%s <-> %s/%s",
			p.A.NodeName, p.A.NICName, p.B.NodeName, p.B.NICName))
	}
	return strings.Join(res, ", ")
}

// parseProbes parses the output of the host-side probe script: one record
// per line, pipe-separated fields:
//
//	node|nic|mac|driver|totalvfs|model|replymac
//
// Blank lines and lines starting with '#' are skipped. A malformed line
// returns an error that quotes it. MACs are lowercased. Whitespace around
// fields is trimmed.
func parseProbes(output string) ([]Probe, error) {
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

// pairs returns the connected pairs in probes: a probe whose ReplyMAC equals
// the MAC of another candidate located on a DIFFERENT node. Each physical
// pair appears exactly once even though both sides usually see it, and
// same-node matches are ignored. The result is sorted deterministically
// (by A.NodeName, A.NICName, B.NodeName, B.NICName).
func pairs(probes []Probe) []Pair {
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

// validate returns an error when the pair cannot carry the test: fewer than
// MinVFs TotalVFs on either side (ErrFewVFs), or a non-mlx5_core NIC on a
// node whose IOMMU is off (ErrNoIOMMU). Errors wrap the sentinels with
// context about which side failed.
func validate(pair Pair, iommuByNode map[string]bool) error {
	if err := validateSide(pair.A, iommuByNode); err != nil {
		return err
	}
	return validateSide(pair.B, iommuByNode)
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

// parseFlag parses a --nic-pair value "<node>/<pf>,<node>/<pf>" into a Pair
// carrying only NodeName and NICName per side. ErrBadFlag on malformed input.
func parseFlag(value string) (Pair, error) {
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
