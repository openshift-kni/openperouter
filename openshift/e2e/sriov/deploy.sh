#!/usr/bin/env bash
#
# Install and configure openperouter (grout datapath) and the SR-IOV network
# operator on an existing OpenShift cluster, for the bare-metal VF-to-VF e2e
# suite (../baremetal/run_tests.sh). This script creates no test objects:
# node policies, trunks, underlays, VNIs and pods belong to the Go suite.
#
# Usage: KUBECONFIG=<path> OPENPEROUTER_BUNDLE_IMAGE=<image> ./deploy.sh
#
# Environment:
#   KUBECONFIG                cluster to install on (required, no default)
#   OPENPEROUTER_BUNDLE_IMAGE openperouter bundle to test (required). It must
#                             match the OCP version: on OCP 5.1 (RHCOS 10) the
#                             grout of the 5-0 bundle crashes, because the
#                             router mounts the host nsenter, which needs a
#                             newer glibc than the RHEL 9 image has. The 5-1
#                             bundle works, e.g.
#                             quay.io/redhat-user-workloads/telco-5g-tenant/openperouter-operator-bundle-5-1:test-latest
#   SRIOV_BUNDLE_IMAGE        default below. The 5.x bundles live under
#                             openshift5/: openshift4/...:v5.0 does not exist.
#
# Safe to re-run: every step skips the work that is already done.
# undeploy.sh removes both operators. The hugepages stay allocated until the
# workers reboot: re-run this script after a reboot.

set -euo pipefail

SRIOV_BUNDLE_IMAGE=${SRIOV_BUNDLE_IMAGE:-registry.redhat.io/openshift5/ose-sriov-network-operator-bundle:v5.0}

OPE_NS=openshift-openperouter
SRIOV_NS=openshift-sriov-network-operator
HUGEPAGES=4096          # 2 MiB pages: 8 GiB in total, grout needs 1 Gi per node

WORK=$(mktemp -d)
trap 'rm -rf "$WORK"' EXIT

# ------------------------------------------------------------------ helpers

log()  { printf '[%(%H:%M:%S)T] %s\n' -1 "$*"; }
die()  { log "ERROR: $*" >&2; exit 1; }

# wait_for <seconds> <description> <command...>
wait_for() {
    local deadline=$((SECONDS + $1)) desc=$2 out
    shift 2
    log "waiting: $desc"
    until out=$("$@" 2>&1); do
        if ((SECONDS >= deadline)); then
            printf '%s\n' "$out" >&2
            die "timed out: $desc"
        fi
        sleep 5
    done
}

# host <node> [args...] : run the script on stdin as root on the node
host() {
    local node=$1 pod
    shift
    pod=$(oc get pod -n openshift-machine-config-operator -l k8s-app=machine-config-daemon \
        --field-selector "spec.nodeName=$node" -o name)
    oc exec -i -n openshift-machine-config-operator "$pod" -c machine-config-daemon -- \
        chroot /rootfs bash -s "$@"
}

worker_names() {
    oc get nodes -l node-role.kubernetes.io/worker -o jsonpath='{.items[*].metadata.name}' | tr ' ' '\n'
}

has_crd() { oc get crd "$1" >/dev/null 2>&1; }

# Pin a tag to its digest, so that a moved tag is not mistaken for the installed bundle.
pin() { skopeo inspect --no-tags --format '{{.Name}}@{{.Digest}}' "docker://$1"; }

csv_name() { oc get csv -n "$1" -l "operators.coreos.com/$2.$1=" -o name; }

csv_succeeded() {
    local csv
    csv=$(csv_name "$1" "$2") && [[ -n $csv ]] &&
        [[ $(oc get -n "$1" "$csv" -o jsonpath='{.status.phase}') == Succeeded ]]
}

# Bundle installed in a namespace, as recorded by operator-sdk
installed_bundle() {
    oc get catalogsource -n "$1" -o json | jq -r '
        [.items[].metadata.annotations["operators.operatorframework.io/injected-bundles"] // empty
         | fromjson | .[].imageTag] | last // ""'
}

# install_bundle <ns> <package> <image> <install mode>
install_bundle() {
    local ns=$1 package=$2 image=$3 mode=$4 current digest
    digest=$(pin "$image") || die "cannot read $image"
    image=$digest
    if [[ -n $(csv_name "$ns" "$package") ]]; then
        current=$(installed_bundle "$ns")
        [[ $current == "$image" ]] ||
            die "$package is already installed from '${current:-unknown}', not from $image: run './undeploy.sh' first"
        log "$package already installed from $image"
    else
        log "installing $package from $image"
        operator-sdk run bundle "$image" --namespace "$ns" --install-mode "$mode" --timeout 10m
    fi
    wait_for 600 "$package CSV Succeeded" csv_succeeded "$ns" "$package"
}

router_pod() {
    oc get pod -n "$OPE_NS" -l app=router --field-selector "spec.nodeName=$1,status.phase=Running" -o name
}

grcli_on() {                     # grcli_on <node> <args...>
    local node=$1
    shift
    oc exec -n "$OPE_NS" "$(router_pod "$node")" -c grout -- grcli "$@"
}

# ------------------------------------------------------------------ preflight

# A test-latest bundle tag can point to an operator image that was never
# pushed: copy the bundle and check that it has the L2Trunk CRD and that every
# image its CSV references exists, before touching the cluster.
check_openperouter_bundle() {
    local dir=$WORK/bundle layer images image
    rm -rf "$dir"
    mkdir -p "$dir/root"
    skopeo copy -q "docker://$1" "dir:$dir/image"
    while read -r layer; do
        tar -xf "$dir/image/${layer#sha256:}" -C "$dir/root"
    done < <(jq -r '.layers[].digest' "$dir/image/manifest.json")
    compgen -G "$dir/root/manifests/*l2trunks.yaml" >/dev/null ||
        die "the openperouter bundle has no L2Trunk CRD"
    images=$(grep -hoE '(quay\.io|registry[^/" ]*)/[^" ,]+' "$dir"/root/manifests/*clusterserviceversion.yaml | sort -u)
    [[ -n $images ]] || die "no image references found in the openperouter CSV"
    for image in $images; do
        pin "$image" >/dev/null || die "the openperouter bundle uses $image, which does not exist"
    done
}

preflight() {
    local tool ope_digest sriov_digest
    for tool in oc jq skopeo operator-sdk tar; do
        command -v "$tool" >/dev/null || die "$tool not found"
    done
    [[ -n ${KUBECONFIG:-} ]] || die "set KUBECONFIG to the cluster to install on"
    [[ -n ${OPENPEROUTER_BUNDLE_IMAGE:-} ]] || die "set OPENPEROUTER_BUNDLE_IMAGE to the openperouter bundle to test"

    oc get nodes >/dev/null || die "cannot reach the cluster"
    ope_digest=$(pin "$OPENPEROUTER_BUNDLE_IMAGE") || die "cannot read $OPENPEROUTER_BUNDLE_IMAGE"
    sriov_digest=$(pin "$SRIOV_BUNDLE_IMAGE") || die "cannot read $SRIOV_BUNDLE_IMAGE"
    log "cluster:      $(oc whoami --show-server)"
    log "openperouter: $ope_digest"
    log "sriov:        $sriov_digest"
    check_openperouter_bundle "$OPENPEROUTER_BUNDLE_IMAGE"
}

# ------------------------------------------------------------------ hugepages

hugepages_allocatable() {
    local node
    [[ -n $(worker_names) ]] || return 1
    for node in $(worker_names); do
        oc get node "$node" -o json | jq -e --argjson mib $((HUGEPAGES * 2)) '
            (.status.conditions | any(.type == "Ready" and .status == "True")) and
            (.status.allocatable["hugepages-2Mi"]
             | if endswith("Gi") then (rtrimstr("Gi") | tonumber * 1024)
               elif endswith("Mi") then (rtrimstr("Mi") | tonumber)
               else 0 end) >= $mib' >/dev/null || return 1
    done
}

# Grout needs 1 Gi of hugepages per router and no operator sets them up.
# Allocate them at runtime and restart the kubelet so that it counts them:
# no MachineConfig and no reboot, but they are lost when the node reboots.
hugepages() {
    local node
    if hugepages_allocatable; then
        log "the workers already have hugepages"
        return
    fi
    for node in $(worker_names); do
        log "$node: allocating $HUGEPAGES hugepages and restarting the kubelet"
        # The kubelet counts the new pages only when it starts. The restart is
        # delayed because it cuts the oc exec this script is running through.
        host "$node" "$HUGEPAGES" <<'EOF'
set -e
nr=/sys/kernel/mm/hugepages/hugepages-2048kB/nr_hugepages
[ "$(cat $nr)" -ge "$1" ] || echo "$1" >$nr
[ "$(cat $nr)" -ge "$1" ] || { echo "only $(cat $nr) hugepages of $1 allocated" >&2; exit 1; }
systemd-run --quiet --on-active=3 systemctl restart kubelet
EOF
    done
    wait_for 300 "hugepages allocatable on the workers" hugepages_allocatable
}

# ------------------------------------------------------------------ catalogs

catalog_ready() {
    [[ $(oc get catalogsource -n openshift-marketplace redhat-operators \
        -o jsonpath='{.status.connectionState.lastObservedState}') == READY ]]
}

catalogs() {
    oc patch OperatorHub cluster --type json \
        -p '[{"op": "add", "path": "/spec/disableAllDefaultSources", "value": false}]'
    wait_for 300 "catalog redhat-operators READY" catalog_ready
}

# ------------------------------------------------------------------ openperouter

webhook_knows_grout() {
    oc get deploy -n "$OPE_NS" webhook -o json |
        jq -e '.spec.template.spec.containers[0].args | index("--datapath=grout") != null' >/dev/null
}

# The bundle starts the webhook without --datapath=grout: it validates with the
# kernel rules and rejects every L2Trunk. Admission only, the router is not
# affected, so the CSV is patched in place instead of fixing the bundle.
fix_webhook_datapath() {
    wait_for 120 "webhook deployment" oc get deploy -n "$OPE_NS" webhook
    if webhook_knows_grout; then
        return
    fi
    log "WARNING: bundle bug, the webhook has no --datapath=grout: patching the CSV"
    oc get -n "$OPE_NS" "$(csv_name "$OPE_NS" openperouter-operator)" -o json | jq '
        (.spec.install.spec.deployments[] | select(.name == "webhook")
         | .spec.template.spec.containers[0].args) += ["--datapath=grout"]' | oc replace -f -
    wait_for 300 "webhook has --datapath=grout" webhook_knows_grout
    oc rollout status -n "$OPE_NS" deploy/webhook --timeout=300s
    wait_for 300 "openperouter-operator CSV Succeeded" csv_succeeded "$OPE_NS" openperouter-operator
}

routers_ready() {
    oc get ds -n "$OPE_NS" -l component=router -o json | jq -e '
        (.items | length) == 1 and (.items[0].status |
            .desiredNumberScheduled > 0 and
            .numberReady == .desiredNumberScheduled and
            .updatedNumberScheduled == .desiredNumberScheduled)' >/dev/null || return 1
    local node
    for node in $(worker_names); do
        grcli_on "$node" -e interface show >/dev/null 2>&1 || return 1
    done
}

openperouter() {
    oc apply -f - <<EOF
apiVersion: v1
kind: Namespace
metadata:
  name: $OPE_NS
  labels:
    pod-security.kubernetes.io/enforce: privileged
    pod-security.kubernetes.io/audit: privileged
    pod-security.kubernetes.io/warn: privileged
    security.openshift.io/scc.podSecurityLabelSync: "false"
EOF
    install_bundle "$OPE_NS" openperouter-operator "$OPENPEROUTER_BUNDLE_IMAGE" AllNamespaces
    fix_webhook_datapath

    # grout.resources replaces the chart defaults entirely, so every request
    # and limit is set: the chart's 500m CPU limit throttles grout, which
    # polls all the time (pings average ~38ms), and no default asks for the
    # hugepages grout needs.
    oc apply -f - <<EOF
apiVersion: network.openperouter.io/v1alpha1
kind: OpenPERouter
metadata:
  name: openperouter
  namespace: $OPE_NS
spec:
  logLevel: debug
  datapath: grout
  nodeSelector:
    node-role.kubernetes.io/worker: ""
  grout:
    resources:
      requests:
        cpu: 500m
        memory: 256Mi
        hugepages-2Mi: 1Gi
      limits:
        cpu: "2"
        memory: 512Mi
        hugepages-2Mi: 1Gi
EOF
    wait_for 900 "routers ready on the workers" routers_ready
}

# ------------------------------------------------------------------ sriov

sriov() {
    oc apply -f - <<EOF
apiVersion: v1
kind: Namespace
metadata:
  name: $SRIOV_NS
  annotations:
    workload.openshift.io/allowed: management
  labels:
    pod-security.kubernetes.io/enforce: privileged
    security.openshift.io/scc.podSecurityLabelSync: "false"
EOF
    install_bundle "$SRIOV_NS" sriov-network-operator "$SRIOV_BUNDLE_IMAGE" OwnNamespace

    # disablePlugins: the mellanox plugin sets the NIC firmware NUM_OF_VFS to
    # numVfs and reboots the node when they differ (the test asks for 4 VFs on
    # NICs whose firmware may be set to another value).
    # disableDrain: nothing else uses these NICs.
    oc apply -f - <<EOF
apiVersion: sriovnetwork.openshift.io/v1
kind: SriovOperatorConfig
metadata:
  name: default
  namespace: $SRIOV_NS
spec:
  enableInjector: true
  enableOperatorWebhook: true
  logLevel: 2
  disableDrain: true
  disablePlugins: [mellanox]
  configDaemonNodeSelector:
    node-role.kubernetes.io/worker: ""
EOF
}

# ------------------------------------------------------------------ main

if [[ ${1:-} == -h || ${1:-} == --help ]]; then
    sed -n '3,/^$/s/^# \{0,1\}//p' "$0"
    exit 0
fi

for phase in preflight hugepages catalogs openperouter sriov; do
    log "==== $phase"
    "$phase"
done
log "setup complete: run openshift/e2e/baremetal/run_tests.sh"
