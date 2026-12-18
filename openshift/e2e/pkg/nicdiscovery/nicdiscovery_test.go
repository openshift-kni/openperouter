// SPDX-License-Identifier:Apache-2.0

package nicdiscovery

import (
	"errors"
	"slices"
	"strings"
	"testing"
)

// The test hosts: two nodes connected by an mlx5 pair and by an e810 pair.
var (
	firstMlx5 = NIC{
		Name: "ens2f1np1", MAC: "0c:42:a1:aa:bb:01", Driver: "mlx5_core", Model: "Mellanox ConnectX-6 Dx",
	}
	secondMlx5 = NIC{
		Name: "ens6f0np0", MAC: "0c:42:a1:cc:dd:01", Driver: "mlx5_core", Model: "Mellanox ConnectX-6 Dx",
	}
	firstE810 = NIC{
		Name: "eno12409np1", MAC: "3c:57:31:aa:bb:02", Driver: "ice", Model: "Intel E810-XXV",
	}
	secondE810 = NIC{
		Name: "eno12409np1", MAC: "3c:57:31:cc:dd:02", Driver: "ice", Model: "Intel E810-XXV",
	}
)

func TestFindConnectedPair(t *testing.T) {
	const (
		firstRoute  = `[{"dst":"1.1.1.1","gateway":"10.0.0.254","dev":"br-ex","prefsrc":"10.0.0.1","flags":[]}]`
		secondRoute = `[{"dst":"1.1.1.1","gateway":"10.0.0.254","dev":"br-ex","prefsrc":"10.0.0.2","flags":[]}]`

		firstProbes = `eno12409np1|3c:57:31:aa:bb:02|ice|Intel E810-XXV|3c:57:31:cc:dd:02
ens2f1np1|0c:42:a1:aa:bb:01|mlx5_core|Mellanox ConnectX-6 Dx|0c:42:a1:cc:dd:01
`
		secondProbes = `eno12409np1|3c:57:31:cc:dd:02|ice|Intel E810-XXV|3c:57:31:aa:bb:02
ens6f0np0|0c:42:a1:cc:dd:01|mlx5_core|Mellanox ConnectX-6 Dx|0c:42:a1:aa:bb:01
`
	)

	tests := []struct {
		name            string
		first           fakeHost
		second          fakeHost
		wanted          PFNames
		want            Pair
		wantErrContains string
	}{
		{
			name:   "picks the preferred pair",
			first:  fakeHost{route: firstRoute, peerIP: "10.0.0.2", probes: firstProbes},
			second: fakeHost{route: secondRoute, peerIP: "10.0.0.1", probes: secondProbes},
			want:   Pair{First: firstMlx5, Second: secondMlx5},
		},
		{
			name:   "returns the wanted pair",
			first:  fakeHost{route: firstRoute, peerIP: "10.0.0.2", probes: firstProbes},
			second: fakeHost{route: secondRoute, peerIP: "10.0.0.1", probes: secondProbes},
			wanted: PFNames{First: "eno12409np1", Second: "eno12409np1"},
			want:   Pair{First: firstE810, Second: secondE810},
		},
		{
			name:   "wanted pair is not connected",
			first:  fakeHost{route: firstRoute, peerIP: "10.0.0.2", probes: firstProbes},
			second: fakeHost{route: secondRoute, peerIP: "10.0.0.1", probes: secondProbes},
			wanted: PFNames{First: "ens2f1np1", Second: "eno12409np1"},
			wantErrContains: "ens2f1np1 <-> eno12409np1 does not match any connected pair, " +
				"available: eno12409np1 <-> eno12409np1, ens2f1np1 <-> ens6f0np0",
		},
		{
			name:            "no candidate NICs",
			first:           fakeHost{route: firstRoute, peerIP: "10.0.0.2"},
			second:          fakeHost{route: secondRoute, peerIP: "10.0.0.1"},
			wantErrContains: ErrNoPairs.Error(),
		},
		{
			name:            "peer without a default route",
			first:           fakeHost{route: firstRoute, peerIP: "10.0.0.2"},
			second:          fakeHost{route: "[]"},
			wantErrContains: `probing the NICs of the first node: finding the IP address of its peer: the default route "[]"`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := FindConnectedPair(tt.first, tt.second, tt.wanted)
			if tt.wantErrContains != "" {
				requireErrorContains(t, err, tt.wantErrContains)
				return
			}
			requireNoError(t, err)
			if got != tt.want {
				t.Fatalf("got %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestParseFlag(t *testing.T) {
	tests := []struct {
		name    string
		input   string
		want    PFNames
		wantErr error
	}{
		{
			name:  "two sides",
			input: "cnfdr24/ens2f1np1,cnfdr28/ens6f0np0",
			want:  PFNames{First: "ens2f1np1", Second: "ens6f0np0"},
		},
		{
			name:  "sides in the opposite order of the nodes",
			input: "cnfdr28/ens6f0np0,cnfdr24/ens2f1np1",
			want:  PFNames{First: "ens2f1np1", Second: "ens6f0np0"},
		},
		{
			name:  "whitespace around sides is tolerated",
			input: " cnfdr24/ens2f1np1 , cnfdr28/ens6f0np0 ",
			want:  PFNames{First: "ens2f1np1", Second: "ens6f0np0"},
		},
		{
			name:  "empty value names no PF",
			input: "",
			want:  PFNames{},
		},
		{
			name:    "one side only",
			input:   "cnfdr24/ens2f1np1",
			wantErr: ErrBadFlag,
		},
		{
			name:    "side without slash",
			input:   "cnfdr24,cnfdr28/ens6f0np0",
			wantErr: ErrBadFlag,
		},
		{
			name:    "side without node",
			input:   "/ens2f1np1,cnfdr28/ens6f0np0",
			wantErr: ErrBadFlag,
		},
		{
			name:    "extra slash in a side",
			input:   "cnfdr24/ens2f1np1/extra,cnfdr28/ens6f0np0",
			wantErr: ErrBadFlag,
		},
		{
			name:    "unknown node",
			input:   "cnfdr24/ens2f1np1,cnfdr99/ens6f0np0",
			wantErr: ErrBadFlag,
		},
		{
			name:    "both sides on the same node",
			input:   "cnfdr24/ens2f1np1,cnfdr24/eno12409np1",
			wantErr: ErrBadFlag,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ParseFlag(tt.input, "cnfdr24", "cnfdr28")
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("got error %v, want %v", err, tt.wantErr)
			}
			if got != tt.want {
				t.Fatalf("got %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestParseProbes(t *testing.T) {
	tests := []struct {
		name            string
		input           string
		want            []probe
		wantErrContains string
	}{
		{
			name: "with and without a reply",
			input: `ens2f1np1|0C:42:A1:AA:BB:01|mlx5_core|Mellanox ConnectX-6 Dx|0C:42:A1:CC:DD:01
eno12409np1|3c:57:31:aa:bb:02|ice|Intel E810-XXV|
`,
			want: []probe{
				{nic: firstMlx5, replyMAC: secondMlx5.MAC},
				{nic: firstE810},
			},
		},
		{
			name:  "empty output",
			input: "",
			want:  nil,
		},
		{
			name:            "too few fields",
			input:           "ens2f1np1|0c:42:a1:aa:bb:01\n",
			wantErrContains: `malformed probe line "ens2f1np1|0c:42:a1:aa:bb:01": got 2 fields, want 5`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parseProbes(tt.input)
			if tt.wantErrContains != "" {
				requireErrorContains(t, err, tt.wantErrContains)
				return
			}
			requireNoError(t, err)
			requireSlicesEqual(t, got, tt.want)
		})
	}
}

func TestConnectedPairs(t *testing.T) {
	tests := []struct {
		name     string
		onFirst  []probe
		onSecond []probe
		want     []Pair
	}{
		{
			name:     "pair seen from both sides appears once",
			onFirst:  []probe{{nic: firstMlx5, replyMAC: secondMlx5.MAC}},
			onSecond: []probe{{nic: secondMlx5, replyMAC: firstMlx5.MAC}},
			want:     []Pair{{First: firstMlx5, Second: secondMlx5}},
		},
		{
			name:     "pair seen from the first node only",
			onFirst:  []probe{{nic: firstMlx5, replyMAC: secondMlx5.MAC}},
			onSecond: []probe{{nic: secondMlx5}},
			want:     []Pair{{First: firstMlx5, Second: secondMlx5}},
		},
		{
			name:     "pair seen from the second node only",
			onFirst:  []probe{{nic: firstMlx5}},
			onSecond: []probe{{nic: secondMlx5, replyMAC: firstMlx5.MAC}},
			want:     []Pair{{First: firstMlx5, Second: secondMlx5}},
		},
		{
			name:     "reply from a NIC that was not listed is ignored",
			onFirst:  []probe{{nic: firstMlx5, replyMAC: "aa:bb:cc:dd:ee:ff"}},
			onSecond: []probe{{nic: secondMlx5}},
			want:     nil,
		},
		{
			name:    "reply from the same node is ignored",
			onFirst: []probe{{nic: firstMlx5, replyMAC: firstE810.MAC}, {nic: firstE810}},
			want:    nil,
		},
		{
			name: "several pairs",
			onFirst: []probe{
				{nic: firstE810, replyMAC: secondE810.MAC},
				{nic: firstMlx5, replyMAC: secondMlx5.MAC},
			},
			onSecond: []probe{
				{nic: secondE810, replyMAC: firstE810.MAC},
				{nic: secondMlx5, replyMAC: firstMlx5.MAC},
			},
			want: []Pair{
				{First: firstE810, Second: secondE810},
				{First: firstMlx5, Second: secondMlx5},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			requireSlicesEqual(t, connectedPairs(tt.onFirst, tt.onSecond), tt.want)
		})
	}
}

func TestPreferredPair(t *testing.T) {
	otherModel := secondMlx5
	otherModel.Model = "Mellanox ConnectX-8"

	tests := []struct {
		name  string
		pairs []Pair
		want  Pair
	}{
		{
			name: "prefers the same-model mlx5 pair over an earlier mixed pair",
			pairs: []Pair{
				{First: firstMlx5, Second: secondE810},
				{First: firstE810, Second: secondE810},
				{First: firstMlx5, Second: secondMlx5},
			},
			want: Pair{First: firstMlx5, Second: secondMlx5},
		},
		{
			name: "falls back to the first pair",
			pairs: []Pair{
				{First: firstMlx5, Second: secondE810},
				{First: firstE810, Second: secondE810},
			},
			want: Pair{First: firstMlx5, Second: secondE810},
		},
		{
			name: "mlx5 pair with different models is not preferred",
			pairs: []Pair{
				{First: firstMlx5, Second: otherModel},
				{First: firstMlx5, Second: secondMlx5},
			},
			want: Pair{First: firstMlx5, Second: secondMlx5},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := preferredPair(tt.pairs); got != tt.want {
				t.Fatalf("got %+v, want %+v", got, tt.want)
			}
		})
	}
}

// fakeHost is the executor of a node. It answers the probe only when asked for
// the address of its peer.
type fakeHost struct {
	route  string
	peerIP string
	probes string
}

func (h fakeHost) Exec(cmd string, args ...string) (string, error) {
	if cmd == "ip" {
		return h.route, nil
	}
	if peerIP := args[len(args)-1]; peerIP != h.peerIP {
		return "", errors.New("unexpected peer IP " + peerIP)
	}
	return h.probes, nil
}

func requireSlicesEqual[T comparable](t *testing.T, got, want []T) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Fatalf("got:  %+v\nwant: %+v", got, want)
	}
}

func requireNoError(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatalf("got error %v, want none", err)
	}
}

func requireErrorContains(t *testing.T, err error, substr string) {
	t.Helper()
	if err == nil {
		t.Fatalf("got no error, want one containing %q", substr)
	}
	if !strings.Contains(err.Error(), substr) {
		t.Fatalf("got error %q, want it to contain %q", err.Error(), substr)
	}
}
