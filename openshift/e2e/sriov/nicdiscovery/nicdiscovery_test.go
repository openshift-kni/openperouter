// SPDX-License-Identifier:Apache-2.0

package nicdiscovery

import (
	"errors"
	"strings"
	"testing"
)

func TestParseProbes(t *testing.T) {
	tests := []struct {
		name            string
		input           string
		want            []Probe
		wantErrContains string
	}{
		{
			name: "multiple lines with comments and blanks",
			input: `
# candidates on cnfdr24, probed towards cnfdr28
cnfdr24|ens2f1np1|0C:42:A1:AA:BB:01|mlx5_core|8|Mellanox ConnectX-6 Dx|0c:42:a1:cc:dd:01

cnfdr24|eno12409np1|3c:57:31:aa:bb:02|ice|128|Intel E810-XXV|
cnfdr28|ens6f0np0|0C:42:A1:CC:DD:01|mlx5_core|5|Mellanox ConnectX-6 Dx|0C:42:A1:AA:BB:01
`,
			want: []Probe{
				{
					Facts: NICFacts{
						NodeName: "cnfdr24",
						NICName:  "ens2f1np1",
						MAC:      "0c:42:a1:aa:bb:01",
						Driver:   "mlx5_core",
						TotalVFs: 8,
						Model:    "Mellanox ConnectX-6 Dx",
					},
					ReplyMAC: "0c:42:a1:cc:dd:01",
				},
				{
					Facts: NICFacts{
						NodeName: "cnfdr24",
						NICName:  "eno12409np1",
						MAC:      "3c:57:31:aa:bb:02",
						Driver:   "ice",
						TotalVFs: 128,
						Model:    "Intel E810-XXV",
					},
				},
				{
					Facts: NICFacts{
						NodeName: "cnfdr28",
						NICName:  "ens6f0np0",
						MAC:      "0c:42:a1:cc:dd:01",
						Driver:   "mlx5_core",
						TotalVFs: 5,
						Model:    "Mellanox ConnectX-6 Dx",
					},
					ReplyMAC: "0c:42:a1:aa:bb:01",
				},
			},
		},
		{
			name:  "empty output",
			input: "",
			want:  nil,
		},
		{
			name:            "too few fields",
			input:           "cnfdr24|ens2f1np1|0c:42:a1:aa:bb:01\n",
			wantErrContains: `malformed probe line "cnfdr24|ens2f1np1|0c:42:a1:aa:bb:01": got 3 fields, want 7`,
		},
		{
			name:            "non-integer totalvfs",
			input:           "cnfdr24|ens2f1np1|0c:42:a1:aa:bb:01|mlx5_core|many|Mellanox ConnectX-6 Dx|\n",
			wantErrContains: `malformed probe line "cnfdr24|ens2f1np1|0c:42:a1:aa:bb:01|mlx5_core|many|Mellanox ConnectX-6 Dx|"`,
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
			requireProbesEqual(t, got, tt.want)
		})
	}
}

func TestPairs(t *testing.T) {
	mlx5A := NICFacts{
		NodeName: "cnfdr24", NICName: "ens2f1np1", MAC: "0c:42:a1:aa:bb:01",
		Driver: "mlx5_core", TotalVFs: 8, Model: "Mellanox ConnectX-6 Dx",
	}
	mlx5B := NICFacts{
		NodeName: "cnfdr28", NICName: "ens6f0np0", MAC: "0c:42:a1:cc:dd:01",
		Driver: "mlx5_core", TotalVFs: 5, Model: "Mellanox ConnectX-6 Dx",
	}
	e810A := NICFacts{
		NodeName: "cnfdr24", NICName: "eno12409np1", MAC: "3c:57:31:aa:bb:02",
		Driver: "ice", TotalVFs: 128, Model: "Intel E810-XXV",
	}
	e810B := NICFacts{
		NodeName: "cnfdr28", NICName: "eno12409np1", MAC: "3c:57:31:cc:dd:02",
		Driver: "ice", TotalVFs: 128, Model: "Intel E810-XXV",
	}

	tests := []struct {
		name   string
		probes []Probe
		want   []Pair
	}{
		{
			name: "pair seen from both sides appears once",
			probes: []Probe{
				{Facts: mlx5A, ReplyMAC: mlx5B.MAC},
				{Facts: mlx5B, ReplyMAC: mlx5A.MAC},
			},
			want: []Pair{{A: mlx5A, B: mlx5B}},
		},
		{
			name: "pair seen from one side only",
			probes: []Probe{
				{Facts: mlx5A, ReplyMAC: mlx5B.MAC},
				{Facts: mlx5B},
			},
			want: []Pair{{A: mlx5A, B: mlx5B}},
		},
		{
			name: "same-node reply is not a cross-node pair",
			probes: []Probe{
				{Facts: mlx5A, ReplyMAC: e810A.MAC},
			},
			want: nil,
		},
		{
			name: "reply from a NIC that was not listed is ignored",
			probes: []Probe{
				{Facts: mlx5A, ReplyMAC: "aa:bb:cc:dd:ee:ff"},
			},
			want: nil,
		},
		{
			name: "result is sorted and normalized regardless of probe order",
			probes: []Probe{
				// The B side probes first, so naive processing would emit
				// {A: mlx5B, B: mlx5A} for this pair.
				{Facts: mlx5B, ReplyMAC: mlx5A.MAC},
				{Facts: e810B, ReplyMAC: e810A.MAC},
				{Facts: e810A, ReplyMAC: e810B.MAC},
				{Facts: mlx5A, ReplyMAC: mlx5B.MAC},
			},
			// "eno12409np1" sorts before "ens2f1np1", so the e810 pair
			// comes first for equal node names.
			want: []Pair{
				{A: e810A, B: e810B},
				{A: mlx5A, B: mlx5B},
			},
		},
		{
			name:   "no probes",
			probes: nil,
			want:   nil,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			requirePairsEqual(t, pairs(tt.probes), tt.want)
		})
	}
}

func TestSelectPair(t *testing.T) {
	mlx5A := NICFacts{
		NodeName: "cnfdr24", NICName: "ens2f1np1", MAC: "0c:42:a1:aa:bb:01",
		Driver: "mlx5_core", TotalVFs: 8, Model: "Mellanox ConnectX-6 Dx",
	}
	mlx5B := NICFacts{
		NodeName: "cnfdr28", NICName: "ens6f0np0", MAC: "0c:42:a1:cc:dd:01",
		Driver: "mlx5_core", TotalVFs: 5, Model: "Mellanox ConnectX-6 Dx",
	}
	mlx5BotherModel := mlx5B
	mlx5BotherModel.Model = "Mellanox ConnectX-8"
	e810A := NICFacts{
		NodeName: "cnfdr24", NICName: "eno12409np1", MAC: "3c:57:31:aa:bb:02",
		Driver: "ice", TotalVFs: 128, Model: "Intel E810-XXV",
	}
	e810B := NICFacts{
		NodeName: "cnfdr28", NICName: "eno12409np1", MAC: "3c:57:31:cc:dd:02",
		Driver: "ice", TotalVFs: 128, Model: "Intel E810-XXV",
	}

	tests := []struct {
		name    string
		pairs   []Pair
		want    Pair
		wantErr error
	}{
		{
			name:  "prefers the same-model mlx5 pair over an earlier mixed pair",
			pairs: []Pair{{A: mlx5A, B: e810B}, {A: e810A, B: e810B}, {A: mlx5A, B: mlx5B}},
			want:  Pair{A: mlx5A, B: mlx5B},
		},
		{
			name:  "falls back to the first pair",
			pairs: []Pair{{A: mlx5A, B: e810B}, {A: e810A, B: e810B}},
			want:  Pair{A: mlx5A, B: e810B},
		},
		{
			name:  "mlx5 pair with different models is not preferred",
			pairs: []Pair{{A: mlx5A, B: mlx5BotherModel}, {A: mlx5A, B: mlx5B}},
			want:  Pair{A: mlx5A, B: mlx5B},
		},
		{
			name:    "no pairs",
			pairs:   nil,
			wantErr: ErrNoPairs,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := selectPair(tt.pairs)
			if tt.wantErr != nil {
				requireErrorIs(t, err, tt.wantErr)
				return
			}
			requireNoError(t, err)
			if got != tt.want {
				t.Fatalf("got %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestValidate(t *testing.T) {
	mlx5 := NICFacts{
		NodeName: "cnfdr24", NICName: "ens2f1np1", MAC: "0c:42:a1:aa:bb:01",
		Driver: "mlx5_core", TotalVFs: 8, Model: "Mellanox ConnectX-6 Dx",
	}
	e810 := NICFacts{
		NodeName: "cnfdr28", NICName: "eno12409np1", MAC: "3c:57:31:cc:dd:02",
		Driver: "ice", TotalVFs: 128, Model: "Intel E810-XXV",
	}
	fewVFs := mlx5
	fewVFs.TotalVFs = MinVFs - 1

	tests := []struct {
		name        string
		pair        Pair
		iommuByNode map[string]bool
		wantErr     error
	}{
		{
			name: "mlx5 pair without IOMMU",
			pair: Pair{A: mlx5, B: withNode(mlx5, "cnfdr28")},
		},
		{
			name: "non-mlx5 pair with IOMMU",
			pair: Pair{A: mlx5, B: e810},
			iommuByNode: map[string]bool{
				mlx5.NodeName: false,
				e810.NodeName: true,
			},
		},
		{
			name:    "non-mlx5 PF on a node without IOMMU",
			pair:    Pair{A: mlx5, B: e810},
			wantErr: ErrNoIOMMU,
		},
		{
			name:    "too few VFs on the A side",
			pair:    Pair{A: fewVFs, B: mlx5},
			wantErr: ErrFewVFs,
		},
		{
			name:    "too few VFs on the B side",
			pair:    Pair{A: mlx5, B: withTotalVFs(e810, MinVFs-1)},
			wantErr: ErrFewVFs,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := validate(tt.pair, tt.iommuByNode)
			if tt.wantErr == nil {
				requireNoError(t, err)
				return
			}
			requireErrorIs(t, err, tt.wantErr)
		})
	}
}

func TestParseFlag(t *testing.T) {
	tests := []struct {
		name    string
		input   string
		want    Pair
		wantErr error
	}{
		{
			name:  "two sides",
			input: "cnfdr24/ens2f1np1,cnfdr28/ens6f0np0",
			want: Pair{
				A: NICFacts{NodeName: "cnfdr24", NICName: "ens2f1np1"},
				B: NICFacts{NodeName: "cnfdr28", NICName: "ens6f0np0"},
			},
		},
		{
			name:  "sides are normalized to A-before-B order",
			input: "cnfdr28/ens6f0np0,cnfdr24/ens2f1np1",
			want: Pair{
				A: NICFacts{NodeName: "cnfdr24", NICName: "ens2f1np1"},
				B: NICFacts{NodeName: "cnfdr28", NICName: "ens6f0np0"},
			},
		},
		{
			name:  "whitespace around sides is tolerated",
			input: " cnfdr24/ens2f1np1 , cnfdr28/ens6f0np0 ",
			want: Pair{
				A: NICFacts{NodeName: "cnfdr24", NICName: "ens2f1np1"},
				B: NICFacts{NodeName: "cnfdr28", NICName: "ens6f0np0"},
			},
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
			name:    "empty side",
			input:   "/ens2f1np1,cnfdr28/ens6f0np0",
			wantErr: ErrBadFlag,
		},
		{
			name:    "extra slash in a side",
			input:   "cnfdr24/ens2f1np1/extra,cnfdr28/ens6f0np0",
			wantErr: ErrBadFlag,
		},
		{
			name:    "empty value",
			input:   "",
			wantErr: ErrBadFlag,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parseFlag(tt.input)
			if tt.wantErr != nil {
				requireErrorIs(t, err, tt.wantErr)
				return
			}
			requireNoError(t, err)
			if got != tt.want {
				t.Fatalf("got %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestChoosePair(t *testing.T) {
	mlx5A := NICFacts{
		NodeName: "cnfdr24", NICName: "ens2f1np1", MAC: "0c:42:a1:aa:bb:01",
		Driver: "mlx5_core", TotalVFs: 8, Model: "Mellanox ConnectX-6 Dx",
	}
	mlx5B := NICFacts{
		NodeName: "cnfdr28", NICName: "ens6f0np0", MAC: "0c:42:a1:cc:dd:01",
		Driver: "mlx5_core", TotalVFs: 5, Model: "Mellanox ConnectX-6 Dx",
	}
	e810A := NICFacts{
		NodeName: "cnfdr24", NICName: "eno12409np1", MAC: "3c:57:31:aa:bb:02",
		Driver: "ice", TotalVFs: 128, Model: "Intel E810-XXV",
	}
	e810B := NICFacts{
		NodeName: "cnfdr28", NICName: "eno12409np1", MAC: "3c:57:31:cc:dd:02",
		Driver: "ice", TotalVFs: 128, Model: "Intel E810-XXV",
	}
	connected := []Pair{
		{A: e810A, B: e810B},
		{A: mlx5A, B: mlx5B},
	}

	tests := []struct {
		name            string
		flagValue       string
		want            Pair
		wantErrContains string
	}{
		{
			name:      "empty flag falls back to the automatic selection",
			flagValue: "",
			want:      Pair{A: mlx5A, B: mlx5B},
		},
		{
			name:      "flag matches a connected pair",
			flagValue: "cnfdr24/ens2f1np1,cnfdr28/ens6f0np0",
			want:      Pair{A: mlx5A, B: mlx5B},
		},
		{
			name:      "flag matches in the reversed orientation",
			flagValue: "cnfdr28/ens6f0np0,cnfdr24/ens2f1np1",
			want:      Pair{A: mlx5A, B: mlx5B},
		},
		{
			name:      "flag picks a non-preferred pair",
			flagValue: "cnfdr24/eno12409np1,cnfdr28/eno12409np1",
			want:      Pair{A: e810A, B: e810B},
		},
		{
			name:            "flag that matches no connected pair",
			flagValue:       "cnfdr24/ens2f1np1,cnfdr28/eno12409np1",
			wantErrContains: `--nic-pair "cnfdr24/ens2f1np1,cnfdr28/eno12409np1" does not match any connected pair`,
		},
		{
			name:            "malformed flag",
			flagValue:       "cnfdr24/ens2f1np1",
			wantErrContains: "malformed NIC pair flag",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := choosePair(tt.flagValue, connected)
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

func withNode(facts NICFacts, node string) NICFacts {
	facts.NodeName = node
	return facts
}

func withTotalVFs(facts NICFacts, totalVFs int) NICFacts {
	facts.TotalVFs = totalVFs
	return facts
}

func requireProbesEqual(t *testing.T, got, want []Probe) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("got %d probes, want %d\ngot:  %+v\nwant: %+v", len(got), len(want), got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("probe %d: got %+v, want %+v", i, got[i], want[i])
		}
	}
}

func requirePairsEqual(t *testing.T, got, want []Pair) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("got %d pairs, want %d\ngot:  %+v\nwant: %+v", len(got), len(want), got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("pair %d: got %+v, want %+v", i, got[i], want[i])
		}
	}
}

func requireNoError(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatalf("got error %v, want none", err)
	}
}

func requireErrorIs(t *testing.T, err, target error) {
	t.Helper()
	if !errors.Is(err, target) {
		t.Fatalf("got error %v, want %v", err, target)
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
