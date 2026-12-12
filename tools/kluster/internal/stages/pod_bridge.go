package stages

import (
	"context"
	"fmt"
	"net/netip"
	"strings"
	"time"

	"github.com/stevetosak/hetzner-cloud-infra/tools/kluster/internal/kube"
	"github.com/stevetosak/hetzner-cloud-infra/tools/kluster/internal/stage"
)

const (
	podBridge = "cni0"
	// flannelSubnetFile is where Flannel writes the pod subnet of its Node. The
	// CNI plugin reads the address of the bridge from it.
	flannelSubnetFile = "/run/flannel/subnet.env"
)

// PodBridge deletes a cni0 that holds the pod subnet of an earlier Node. A Node
// that was deleted and registers again can get another pod subnet. Flannel
// follows it, with its subnet file and flannel.1, but nothing changes the bridge:
// the bridge plugin refuses it ("cni0" already has an IP address different
// from …), so no pod with its own address starts, while the Node shows Ready.
// A reboot clears it too. No pod works on such a bridge, so nothing is cut,
// and the plugin makes it again for the next pod.
//
// It runs on the machine and reads the Control Plane.
type PodBridge struct {
	ControlPlane stage.Exec
	Node         string
	Every        time.Duration
	Timeout      time.Duration
}

func (PodBridge) Name() string    { return "pod-bridge" }
func (PodBridge) Runbook() string { return manualRunbook }

func (b PodBridge) Probe(ctx context.Context, h *stage.Host) (stage.Status, error) {
	out, err := h.Exec.Run(ctx, "if ip link show "+podBridge+" >/dev/null 2>&1; then ip -4 -o addr show dev "+podBridge+" | awk '{print $4}'; fi")
	if err != nil {
		return stage.Status{}, err
	}
	held := strings.Fields(out)
	if len(held) == 0 {
		return stage.Status{Done: true, Detail: "no address on " + podBridge + ": the next pod sets it"}, nil
	}
	want, err := b.address(ctx)
	if err != nil {
		return stage.Status{}, err
	}
	if want == "" {
		return stage.Status{Detail: "Node " + b.Node + " has no pod subnet yet"}, nil
	}
	for _, a := range held {
		if a != want {
			return stage.Status{Detail: fmt.Sprintf("%s holds %s, and the pod subnet of Node %s needs %s", podBridge, a, b.Node, want)}, nil
		}
	}
	return stage.Status{Done: true, Detail: podBridge + " holds " + want}, nil
}

// address is what the bridge must hold: the first address of the Node's pod
// subnet. It is "" while there is no Node or it has no subnet.
func (b PodBridge) address(ctx context.Context) (string, error) {
	nodes, err := kube.Kubectl{Exec: b.ControlPlane}.Nodes(ctx)
	if err != nil {
		return "", err
	}
	for _, n := range nodes {
		if n.Name != b.Node || n.PodCIDR == "" {
			continue
		}
		p, err := netip.ParsePrefix(n.PodCIDR)
		if err != nil {
			return "", fmt.Errorf("the pod subnet of Node %s: %w", b.Node, err)
		}
		return netip.PrefixFrom(p.Masked().Addr().Next(), p.Bits()).String(), nil
	}
	return "", nil
}

func (b PodBridge) Preview(context.Context, *stage.Host) (string, error) {
	return fmt.Sprintf("# only when %s holds another pod subnet than Node %s:\n# wait up to %s until Flannel has written the Node's subnet to %s\n%s",
		podBridge, b.Node, b.Timeout, flannelSubnetFile, deleteLink(podBridge)), nil
}

// Act waits for Flannel first: the plugin would make the bridge again from the
// old subnet file.
func (b PodBridge) Act(ctx context.Context, h *stage.Host) error {
	var last stage.Status
	err := waitFor(ctx, b.Timeout, b.Every, func() (stage.Status, error) {
		want, err := b.address(ctx)
		if err != nil {
			return stage.Status{}, err
		}
		last = stage.Status{Detail: "Node " + b.Node + " has no pod subnet yet"}
		if want != "" {
			last, err = probe(ctx, h, []check{{"the subnet of " + want + " in " + flannelSubnetFile,
				"grep -qx 'FLANNEL_SUBNET=" + want + "' " + flannelSubnetFile}})
		}
		return last, err
	})
	if err != nil {
		return err
	}
	if !last.Done {
		return fmt.Errorf("waited %s for Flannel on Node %s, %s; %s stays as it is: check the Node's pod in kube-flannel, then run again",
			b.Timeout, b.Node, last.Detail, podBridge)
	}
	_, err = h.Exec.Run(ctx, deleteLink(podBridge))
	return err
}

// deleteLink is the command that deletes a network interface if it is there.
func deleteLink(name string) string {
	return "if ip link show " + name + " >/dev/null 2>&1; then ip link delete " + name + "; fi\n"
}
