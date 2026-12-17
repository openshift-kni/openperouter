// SPDX-License-Identifier:Apache-2.0

package sriov

import (
	"fmt"
	"path"
	"strconv"
	"strings"

	"github.com/openperouter/openperouter/e2etests/pkg/executor"
)

// VFCount returns how many VFs the PF currently has on the host.
func VFCount(nodeExec executor.Executor, pf string) (int, error) {
	out, err := nodeExec.Exec("cat", fmt.Sprintf("/sys/class/net/%s/device/sriov_numvfs", pf))
	if err != nil {
		return 0, fmt.Errorf("reading sriov_numvfs of %s: %w", pf, err)
	}
	count, err := strconv.Atoi(strings.TrimSpace(out))
	if err != nil {
		return 0, fmt.Errorf("parsing sriov_numvfs of %s: %w", pf, err)
	}
	return count, nil
}

// VFPCIAddress returns the PCI address of a VF, e.g. "0000:07:00.2".
func VFPCIAddress(nodeExec executor.Executor, pf string, vfIndex int32) (string, error) {
	out, err := nodeExec.Exec("readlink", "-f", vfPath(pf, vfIndex))
	if err != nil {
		return "", fmt.Errorf("resolving the PCI address of VF%d of %s: %w", vfIndex, pf, err)
	}
	return path.Base(strings.TrimSpace(out)), nil
}

// VFNetdev returns the kernel interface name of a VF. It fails when the VF
// does not exist or has no netdev on the host, e.g. because the router moved
// it into its network namespace.
func VFNetdev(nodeExec executor.Executor, pf string, vfIndex int32) (string, error) {
	out, err := nodeExec.Exec("ls", vfPath(pf, vfIndex)+"/net")
	if err != nil {
		return "", fmt.Errorf("listing the netdev of VF%d of %s: %w", vfIndex, pf, err)
	}
	netdev := strings.TrimSpace(out)
	if netdev == "" {
		return "", fmt.Errorf("VF%d of %s has no netdev on the host", vfIndex, pf)
	}
	return netdev, nil
}

// VFReleased reports whether the netdev of a VF is back on the host, or the VF
// is gone entirely. The script exits nonzero while grout still holds the VF:
// that is a "not yet", not an error.
func VFReleased(nodeExec executor.Executor, pf string, vfIndex int32) bool {
	_, err := nodeExec.Exec("bash", "-c",
		fmt.Sprintf(`[ ! -e %[1]s ] || [ -n "$(ls %[1]s/net 2>/dev/null)" ]`, vfPath(pf, vfIndex)))
	return err == nil
}

// SetVF sets attributes of a VF through its PF, e.g. "trust", "on".
func SetVF(nodeExec executor.Executor, pf string, vfIndex int32, attributes ...string) error {
	args := append([]string{"link", "set", pf, "vf", fmt.Sprint(vfIndex)}, attributes...)
	out, err := nodeExec.Exec("ip", args...)
	if err != nil {
		return fmt.Errorf("setting %v on VF%d of %s: %w: %s", attributes, vfIndex, pf, err, out)
	}
	return nil
}

func vfPath(pf string, vfIndex int32) string {
	return fmt.Sprintf("/sys/class/net/%s/device/virtfn%d", pf, vfIndex)
}
