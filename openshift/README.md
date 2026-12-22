# OpenShift Downstream Images

Production and staging container images for the OpenPERouter operator on OpenShift.

## Image streams:

### Production

#### [`registry.redhat.io/openshift4-dev-preview-beta/openperouter-rhel9-operator`](https://catalog.redhat.com/en/software/containers/openshift4-dev-preview-beta/openperouter-rhel9-operator/685d58c568b1e69d3c4ba222)

Operator image. Contains PERouter binaries and latest RH approved FRR RPMs.
Source: `Dockerfile.openshift`

#### [`registry.redhat.io/openshift4-dev-preview-beta/openperouter-operator-bundle`](https://catalog.redhat.com/en/software/containers/openshift4-dev-preview-beta/openperouter-operator-bundle/685d58c58e4198555c77cfaf)

Production operator bundle. Can be installed via [Catalog Subscription](#catalog-subscription) or
via [Bundle Deployment](#bundle-deployment).
Source: `operator/bundle.Dockerfile.openshift`

#### [`registry.redhat.io/openshift4-dev-preview-beta/openperouter-edge-rhel10-operator`](https://catalog.redhat.com/en/software/containers/openshift4-dev-preview-beta/openperouter-edge-rhel10-operator/69ef0b468eb7117ec2f9dbb8)

Operartor edge image with:
- PERouter code
- FRR, Grout, DPDK binaries built from sources (see git submodules and `Dockerfile.edge.openshift`)

### Quay

Before being available in production registries, images can be pulled for testing from https://quay.io.

#### [`quay.io/redhat-user-workloads/telco-5g-tenant/openperouter-operator-5-0`](https://quay.io/repository/redhat-user-workloads/telco-5g-tenant/openperouter-operator-5-0?)

Operator image
tags:
- `latest`: last build from the release branch
- `pr-<N>`: built with last pushed commit for PR N
- `on-pr-<revision>`: built from the specific PR revision
- `<revision>`: built from the specifig git revision (main/release branch only)


#### [`quay.io/redhat-user-workloads/telco-5g-tenant/openperouter-operator-bundle-5-0`](https://quay.io/repository/redhat-user-workloads/telco-5g-tenant/openperouter-operator-bundle-5-0)

Operator bundle images that can be installed via [Bundle Deployment](#bundle-deployment) method.
tags:
- `latest`: **be aware**: the operator image referenced in this build is **not** the latest from quay.io published image, but the one referenced 
  in `operator/bundle/overlay/pin_images.in.yaml` at the time of the bundle build.
- `test-latest`, `test-<revision>`: operator bundle at latest (or specify) commit.
- `edge-latest`, `edge-<revision>`: operator bundle to deply edge image at latest (or specify) commit.
- `test-pr-<N>`, `test-<revision>`: reference the last operator image build from PR N, or the specified commit. 
- `edge-pr-<N>`, `edge-<revision>`: reference the last operator edge image build from PR N, or the specified commit. 


#### [`quay.io/redhat-user-workloads/telco-5g-tenant/openperouter-operator-edge-5-0`](https://quay.io/repository/redhat-user-workloads/telco-5g-tenant/openperouter-operator-edge-5-0?)

Operator edge image
tags:
- `latest`: last build from the release branch
- `pr-<N>`: built with last pushed commit for PR N
- `on-pr-<revision>`: built from the specific PR revision
- `<revision>`: built from the specifig git revision (main/release branch only)

## Install operator downstream builds

### Catalog Subscription

Create the following resource to install
```
apiVersion: v1
kind: Namespace
metadata:
  name: openshift-openperouter
  labels:
    pod-security.kubernetes.io/enforce: privileged
---
apiVersion: operators.coreos.com/v1
kind: OperatorGroup
metadata:
  name: openshift-openperouter
  namespace: openshift-openperouter
---
apiVersion: operators.coreos.com/v1alpha1
kind: Subscription
metadata:
  name: openperouter-operator
  namespace: openshift-openperouter
spec:
  channel: alpha
  installPlanApproval: Automatic
  name: openperouter-operator
  source: openperouter-catalog
  sourceNamespace: openshift-marketplace
EOF
```

### Bundle Deployment

A bundle image can be deployed via:

```sh
BUNDLE_IMAGE=quay.io/redhat-user-workloads/telco-5g-tenant/openperouter-operator-bundle-5-0

cat <<EOF | oc apply -f -
apiVersion: v1
kind: Namespace
metadata:
  name: openshift-openperouter
  labels:
    pod-security.kubernetes.io/enforce: privileged
EOF

operator-sdk run bundle "$BUNDLE_IMAGE" \
  --namespace openshift-openperouter \
  --timeout 5m
```


## OpenShift edge image

### Build

Following instruction must run on a Fedora or RHEL system, as it requires `subscription-manager` tool and `podman`.

```
$ subscription-manager register --force --username ... --password ...

# or

$ subscription-manager register --force --org ... --activationkey ...
```

Then, build the image with
```
# Share the entitlement with the build
TMPDIR=$(mktemp -d)
cp -r /etc/pki/entitlement "$TMPDIR/entitlement"
cp -r /etc/rhsm "$TMPDIR/rhsm"

# Build the image
podman build -v "$TMPDIR/entitlement:/run/secrets/etc-pki-entitlement:Z"  \
               -v "$TMPDIR/rhsm:/run/secrets/rhsm:Z" \
               -f Dockerfile.openshift .
```

### Refreshing RPM lockfiles

The `openshift/frr/rpms.in.yaml` / `openshift/frr/rpms.lock.yaml` pair declares
the RPM dependencies Konflux prefetches for the hermetic OpenShift image build
using `Dockerfile.openshift`. `frr`, `grout`, and `grout-frr` are pulled from
Fast Datapath (FDP), via the `fast-datapath-for-rhel-9-x86_64-rpms` repository,
instead of a prebuilt FRR base image.

This scope uses `openshift/redhat.repo`.
MintMaker refreshes the FRR lockfile with `Dockerfile.openshift` image bumps when
the Konflux namespace has an [activation-key secret](https://konflux-ci.dev/docs/building/activation-keys-subscription/)
and Red Hat registry credentials.

### When to refresh

Update this scope whenever:

- A package is added or removed in the `dnf install` lines of the runtime stage
  in `Dockerfile.openshift`.
- You want to pick up newer package versions of `registry.redhat.io/ubi9/ubi`.

### Steps

1. **Edit the scope's `rpms.in.yaml`** — add or remove entries in the `packages`
   list to match the packages installed by `dnf` in the corresponding Dockerfile
   stage.

2. **Regenerate the scope's `rpms.lock.yaml`**:
 Follow instructions at 
 https://konflux-ci.dev/docs/building/activation-keys-subscription/#configuring-an-rpm-lockfile-for-hermetic-builds

 
```bash
# Share the entitlement with podman
TMPDIR=$(mktemp -d)
cp -r /etc/pki/entitlement "$TMPDIR/entitlement"
cp -r /etc/rhsm "$TMPDIR/rhsm"

podman run -it -v `pwd`:/src:Z -v "$TMPDIR/entitlement:/run/secrets/etc-pki-entitlement:Z"  \
               -v "$TMPDIR/rhsm:/run/secrets/rhsm:Z" registry.redhat.io/ubi9/ubi:9.8-1793580630 bash

dnf install -y python3-pip skopeo
pip install https://github.com/konflux-ci/rpm-lockfile-prototype/archive/refs/tags/v0.13.1.tar.gz

dnf config-manager --set-enabled "codeready-builder-for-rhel-9-x86_64-rpms,rhel-9-for-x86_64-baseos-rpms,rhel-9-for-x86_64-appstream-rpms,fast-datapath-for-rhel-9-x86_64-rpms";

# clean redhat.repo by removing all the disabled repositories
awk 'BEGIN{RS=""; ORS="\n\n"} /^#/ || /enabled = 1/' /etc/yum.repos.d/redhat.repo > /src/openshift/redhat.repo
sed -i -e 's|^sslclientkey = .*|sslclientkey = $SSL_CLIENT_KEY|' -e 's|^sslclientcert = .*|sslclientcert = $SSL_CLIENT_CERT|' /src/openshift/redhat.repo

cp /run/secrets/etc-pki-entitlement/* /etc/pki/entitlement/
skopeo login registry.redhat.io

# Set DNF_VAR_SSL_CLIENT_KEY and DNF_VAR_SSL_CLIENT_CERT to the paths of the
# matching key and certificate copied into /etc/pki/entitlement/ above.

# FDP FRR runtime scope
cd /src; rpm-lockfile-prototype --debug --outfile openshift/frr/rpms.lock.yaml openshift/frr/rpms.in.yaml
```

3. **Commit the scope's `rpms.in.yaml` and `rpms.lock.yaml`** together.

## Hardware-emulation e2e on dev-scripts

Set `OPENPEROUTER_DATAPATH=grout-sriov-emulated` for both `openshift/e2e/deploy.sh` and
`openshift/e2e/run_tests.sh`. Run deployment from the dev-scripts directory
with the cluster installed and `KUBECONFIG` exported. The host needs
libvirt 11.0 or newer for VLAN filtering on Linux bridge ports. Cluster VMs
need the Q35 machine type. Worker VMs need at least 12 GiB of RAM; set
`WORKER_MEMORY=12288` in `config_${USER}.sh` to reserve two 1 GiB hugepages
while leaving enough memory for cluster pods.

Deployment restarts the VMs with an Intel virtual IOMMU, an igb and a
virtio underlay NIC, and a separate VLAN-filtering bridge per VM. The
bridge connects the emulated `toleafkind1` PF to six virtio VFs. VF 0 and
1 trunk VLANs 33 and 44, VF 2 and 3 are access ports for VLAN 33, and VF 4
and 5 are access ports for VLAN 44. The lane deploys Grout with PCI underlay
ports and runs the same hardware-emulation suite as `make qemu-e2etests`.
