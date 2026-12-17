# shellcheck shell=bash
#
# Lists the spare SR-IOV NICs of a node and asks, through each of them, who
# owns the IP address of the peer node. Prints one line per NIC:
#
#   nic|mac|driver|model|replymac
#
# Usage: probe_nics.sh <peer IP>
peer_ip=$1

supports_sriov() { [ -e "$nic_dir/device/sriov_totalvfs" ]; }
has_link()       { [ "$(cat "$nic_dir/carrier" 2>/dev/null)" = 1 ]; }

# The cluster network uses the NICs that have a master.
is_enslaved()    { [ -e "$nic_dir/master" ]; }

driver_name() { basename "$(readlink "$nic_dir/device/driver")" 2>/dev/null; }

model_name() {
  pci_address=$(basename "$(readlink "$nic_dir/device")")
  lspci -s "$pci_address" 2>/dev/null | sed 's/.* controller: //; s/ (rev .*//'
}

# Linux answers ARP on whichever NIC received the request, so the MAC in the
# reply identifies the NIC at the other end of the link. `arping -D` asks from
# 0.0.0.0, so the nodes need no address on the probed NICs. It exits nonzero
# when it does get a reply: the pipe ignores that, so do not set pipefail.
mac_answering_for_peer() {
  arping -D -c 3 -w 3 -I "$nic" "$peer_ip" 2>/dev/null |
    grep -oP 'reply from .*\[\K[^]]+' | head -1
}

for nic_dir in /sys/class/net/*; do
  supports_sriov || continue
  is_enslaved && continue
  has_link || continue

  nic=${nic_dir##*/}
  mac=$(cat "$nic_dir/address")
  printf '%s|%s|%s|%s|%s\n' \
    "$nic" "$mac" "$(driver_name)" "$(model_name)" "$(mac_answering_for_peer)"
done
