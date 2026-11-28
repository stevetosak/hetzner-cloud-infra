---
title: "A self-hosted node joined live from behind NAT and passed the three checks"
description: "The Providers Plan's live step of 2026-11-28: the Stage byo-node-settings, the live mesh, the reset VM ts1-wk1 joined live over the site's Tailscale route, passed the three checks of Part B's finish line, and came back after a power-off with no node add."
type: log
date: 2026-11-28
topics: [provisioning, kubernetes, networking]
---

The [rehearsal of 2026-11-26](2026-11-27-a-self-hosted-node-joined-the-rehearsal-from-behind-nat-and-passed-the-three-checks.md)
showed the whole path of a self-hosted machine joining the cluster, and two
gaps that had to close before live: pods inherited the site router's resolvers
and search domains, and the VM lost its Node at every boot, because cloud-init
wrote `/etc/hosts` again without the Control Plane endpoint. This piece of work
closed both, prepared live for a member outside Hetzner, joined `ts1-wk1` and
ran the three checks of Part B of the
[Providers Plan](../plans/providers-the-platform-adapts-to-more-than-one.md).

## The two gaps closed in a kluster Stage

The operator chose a kluster Stage over cloud-init data in Proxmox, which only
that site would carry. The Stage **byo-node-settings** runs after kube-prep on
byo machines only
([Add a bring-your-own machine](../runbook/workers.md#add-a-bring-your-own-machine)).
It writes `/etc/kluster/resolv.conf` with `1.1.1.1` and `9.9.9.9` and no search
line, and the byo kubelet gets `--resolv-conf` pointing at it; a file of its own
is the same on every provider, where a systemd-networkd drop-in would depend on
the name netplan gives the interface. It also writes
`/etc/cloud/cloud-init.disabled`, which keeps the endpoint line and stops a
changed Cloud-Init setting in Proxmox from giving the VM new host keys.
`--resolv-conf` was read in the kubelet's source of release 1.37 before the
choice. The Stage merged in PR #180 with unit tests that run its script and
Probe in bash under a temporary root.

Before the reset, cloud-init off was tried on the old VM through the guest
agent: after a reboot, `cloud-init status` said disabled, the host key and the
`k8s-cp.tosak.internal` line were unchanged, and DNS resolved. The VM was then
destroyed and cloned again from template 9000 with the same address, disk size
and boot setting. Its new ED25519 host key was read from the serial console
socket, and the runbook's first-login checks passed over a jump through the
Proxmox host with only that key.

## Live got the mesh, the mesh port and Flannel's second interface

Live had never run `wg-mesh`. PR #181 gave the live Node set the mesh subnets
(`10.101.0.0/24` for hel1, `10.101.1.0/24` for ts1) and the four Hetzner
machines' addresses, and `kluster node mesh --apply` brought `wg-mesh` up on
all four at MTU 1400 and port 51821, with no peers yet because all four share
one site. PR #182 set `allow_mesh_udp = true`; `terraform apply` changed two
firewalls, and the Hetzner API read back UDP 51821 open on the Control Plane's
and the Workers' firewalls. `core/cni/flannel.yaml` is not synced, so its
second `--iface-regex=^10\.101\.` was applied by hand after `kubectl diff`
showed only that line. Every Flannel pod kept its private-network interface,
read before and after from its `Using interface` log line, with no restart, and
a test pod on k8swk1 resolved `kubernetes.default` and pinged CoreDNS on k8swk2
with a 1322-byte payload.

## ts1-wk1 joined and passed checks 1 and 2

`kluster node add ts1-wk1` ran twice: run 1 wrote the Node set entry (site
ts1, byo, mesh address `10.101.1.1`), and run 2 joined the machine over the
site's Tailscale route from 16:04:30 to 16:06:19 UTC, with the host key read
on the console pinned. Every Hetzner `wg-mesh` got the peer, the Node went
Ready at `10.101.1.1` with providerID `kluster://ts1/ts1-wk1`, the site
firewall loaded, and SSH at the LAN address stopped answering.

The first check ran from netshoot DaemonSets on hel1 and ts1 and a Service in
front of the hel1 pods. A pod's `resolv.conf` held only the cluster search
domains and the cluster DNS, and a pod with `dnsPolicy: Default` held only
`1.1.1.1` and `9.9.9.9`: the router's domains were gone. The Service and an
outside name resolved; a do-not-fragment ping of 1322 bytes passed and 1323
was refused in both directions between `ts1-wk1` and every Hetzner Node; 4 MiB
iperf3 transfers completed both ways with every Node and through the Service.
The round trip was about 60 ms, and uploads from the site ran at 80 to 86
Mbit/s.

The second check read the Node and the cloud controller. The Node carried the
ts1 profile labels, the `tosak.net/reliability=best-effort:NoSchedule` taint
and `exclude-from-external-load-balancers`. The hcloud cloud controller logged
only failed lookups of the providerID and no delete; the Hetzner API listed
only k8swk1 to k8swk3 as targets of both load balancers; and no
`hcloud-csi-node` pod ran on `ts1-wk1`, whose CSINode listed no driver.

## The third check: removed after a power-off, back by itself

A Deployment `wanderer` that tolerated the taint and preferred site ts1 ran
on `ts1-wk1` when the VM was stopped from Proxmox at 16:22:38 UTC. The Node
went Unknown at 16:23:37, and the pod ran again on k8swk2 by 16:28:32, moved by
the taint-based eviction. node-controller added the out-of-service taint at
16:43:34 and deleted the Node at 16:48:40, 26 minutes after the stop, as in the
rehearsal.

The VM was started again at 16:48:59 and booted at 16:49:05. **This time the
kubelet registered the Node by itself at 16:49:11, with no `node add`**, and
it was Ready at 16:49:14 with its providerID, mesh address and taint. Inside
the VM, read through the guest agent, `cloud-init status` was disabled,
`/etc/hosts` still held the Control Plane endpoint, and
`/etc/kluster/resolv.conf` held the two public resolvers. The kubelet cannot
set the profile labels itself, so they were missing; `kluster node add
ts1-wk1 --apply` with no flags found every other Stage done and wrote them
back at 16:50:23. Only DaemonSet pods ran on the Node afterwards, and
`wanderer` stayed on k8swk2. The test namespaces were deleted.

## Findings

iperf3 through a ClusterIP Service without `sessionAffinity: ClientIP` can
send its control and data connections to two different backends; the test then
hangs and leaves the server busy for later tests.

`terraform init` in `infra/shared` refused to run because
`.terraform/providers` held two symlinks into a plugin cache that a session of
2026-09-20 had deleted; removing the two links fixed it.

The VM cloned from the template reports cloud-init as `degraded done`, only
because Proxmox still writes the deprecated `user` key.
