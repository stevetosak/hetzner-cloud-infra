package stages

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stevetosak/hetzner-cloud-infra/tools/kluster/internal/stage"
)

// nodeWithSubnet is the Node list of a cluster whose Node tswk1 has the pod
// subnet cidr, "" for none yet.
func nodeWithSubnet(cidr string) string {
	return fmt.Sprintf(`{"items":[{"metadata":{"name":"k8s-cp"},"spec":{"podCIDR":"10.244.0.0/24"}},
{"metadata":{"name":"tswk1"},"spec":{"podCIDR":%q}}]}`, cidr)
}

func TestPodBridgeProbe(t *testing.T) {
	for _, c := range []struct {
		name, held, nodes string
		done              bool
		detail            string
	}{
		{"no bridge, or one with no address: the next pod sets it", "", nodeWithSubnet("10.244.7.0/24"), true, "no address on cni0"},
		{"a first join asks for no subnet", "", `{"items":[]}`, true, "no address on cni0"},
		{"the Node's own subnet", "10.244.7.1/24\n", nodeWithSubnet("10.244.7.0/24"), true, "holds 10.244.7.1/24"},
		{"the subnet of the Node before", "10.244.6.1/24\n", nodeWithSubnet("10.244.7.0/24"), false, "cni0 holds 10.244.6.1/24, and the pod subnet of Node tswk1 needs 10.244.7.1/24"},
		{"the same address in another prefix", "10.244.7.1/16\n", nodeWithSubnet("10.244.7.0/24"), false, "holds 10.244.7.1/16"},
		{"an old address beside the right one", "10.244.7.1/24\n10.244.6.1/24\n", nodeWithSubnet("10.244.7.0/24"), false, "holds 10.244.6.1/24"},
		{"no subnet yet", "10.244.6.1/24\n", nodeWithSubnet(""), false, "no pod subnet yet"},
		{"Plan Mode, the Node still gone", "10.244.6.1/24\n", `{"items":[]}`, false, "no pod subnet yet"},
	} {
		t.Run(c.name, func(t *testing.T) {
			b := PodBridge{ControlPlane: &scriptHost{out: map[string]string{"": c.nodes}}, Node: "tswk1"}
			st, err := b.Probe(context.Background(), &stage.Host{Exec: &scriptHost{out: map[string]string{"if ip link show cni0 ": c.held}}})
			if err != nil {
				t.Fatal(err)
			}
			if st.Done != c.done || !strings.Contains(st.Detail, c.detail) {
				t.Errorf("got %+v, want done %v and %q", st, c.done, c.detail)
			}
		})
	}
}

func TestPodBridgeRefusesASubnetItCannotRead(t *testing.T) {
	b := PodBridge{ControlPlane: &scriptHost{out: map[string]string{"": nodeWithSubnet("10.244.7.0")}}, Node: "tswk1"}
	if _, err := b.Probe(context.Background(), &stage.Host{Exec: &scriptHost{out: map[string]string{"if ip link": "10.244.6.1/24"}}}); err == nil {
		t.Error("a pod subnet with no prefix length passed")
	}
}

// netnsMachine runs each command in a network namespace of its own, where the
// test may make and delete interfaces without root, with /run/flannel in a
// temporary directory.
type netnsMachine struct {
	t       *testing.T
	pid     int
	flannel string
}

func newNetnsMachine(t *testing.T) *netnsMachine {
	t.Helper()
	for _, tool := range []string{"unshare", "nsenter", "ip", "awk"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skip(err)
		}
	}
	holder := exec.Command("unshare", "-rn", "sh", "-c", "ip link add probe0 type bridge && ip link delete probe0 && echo up && exec cat")
	stdin, err := holder.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := holder.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := holder.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { stdin.Close(); holder.Wait() })
	if line, _ := bufio.NewReader(stdout).ReadString('\n'); line != "up\n" {
		t.Skip("this kernel lets no unprivileged user make a bridge in a namespace")
	}
	return &netnsMachine{t: t, pid: holder.Process.Pid, flannel: t.TempDir()}
}

func (m *netnsMachine) Run(ctx context.Context, cmd string) (string, error) {
	cmd = strings.ReplaceAll(cmd, filepath.Dir(flannelSubnetFile), m.flannel)
	out, err := exec.CommandContext(ctx, "nsenter", "--preserve-credentials", "-U", "-n", "-t", strconv.Itoa(m.pid), "bash", "-c", cmd).CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("%w: %s", err, out)
	}
	return string(out), nil
}

func (m *netnsMachine) WriteFile(context.Context, string, string, os.FileMode) error {
	m.t.Error("PodBridge wrote a file")
	return nil
}
func (m *netnsMachine) ReadFile(context.Context, string) (string, error) { return "", nil }

// subnet is Flannel writing the pod subnet it follows.
func (m *netnsMachine) subnet(address string) {
	m.t.Helper()
	content := "FLANNEL_NETWORK=10.244.0.0/16\nFLANNEL_SUBNET=" + address + "\nFLANNEL_MTU=1350\nFLANNEL_IPMASQ=true\n"
	if err := os.WriteFile(filepath.Join(m.flannel, filepath.Base(flannelSubnetFile)), []byte(content), 0o600); err != nil {
		m.t.Fatal(err)
	}
}

func (m *netnsMachine) must(cmd string) string {
	m.t.Helper()
	out, err := m.Run(context.Background(), cmd)
	if err != nil {
		m.t.Fatal(err)
	}
	return out
}

// returningNode is the Control Plane while the machine's Node comes back: it
// answers the Node list, and step runs before each answer.
type returningNode struct {
	scriptHost
	asked int
	step  func(asked int) string
}

func (c *returningNode) Run(context.Context, string) (string, error) {
	c.asked++
	return c.step(c.asked), nil
}

// The fault this Stage is for: the Node came back with another pod subnet,
// and cni0 holds the old one. The bridge goes only after Flannel has written the
// new subnet; before that, the plugin would make it again from the old file.
func TestPodBridgeDeletesTheOldBridgeOnceFlannelFollows(t *testing.T) {
	m := newNetnsMachine(t)
	m.subnet("10.244.6.1/24")
	m.must("ip link add cni0 type bridge && ip addr add 10.244.6.1/24 dev cni0 && ip link set cni0 up")
	cp := &returningNode{step: func(asked int) string {
		if asked > 1 {
			m.must("ip link show cni0")
		}
		switch {
		case asked < 3:
			return nodeWithSubnet("")
		case asked == 5:
			m.subnet("10.244.7.1/24")
		}
		return nodeWithSubnet("10.244.7.0/24")
	}}
	b := PodBridge{ControlPlane: cp, Node: "tswk1", Every: time.Millisecond, Timeout: time.Minute}
	h := &stage.Host{Name: "tswk1", Exec: m}
	out := &strings.Builder{}
	if err := stage.Run(context.Background(), []stage.Stage{b}, h, stage.Options{Apply: true, Out: out}); err != nil {
		t.Fatal(err)
	}
	if cp.asked != 5 {
		t.Errorf("the bridge went after %d reads of the Node, want 5: once Flannel had followed", cp.asked)
	}
	if left := m.must("ip -o link show type bridge"); left != "" {
		t.Errorf("the old bridge is still there: %s", left)
	}

	// The plugin makes the bridge again for the next pod: it stays.
	m.must("ip link add cni0 type bridge && ip addr add 10.244.7.1/24 dev cni0")
	out.Reset()
	if err := stage.Run(context.Background(), []stage.Stage{b}, h, stage.Options{Apply: true, Out: out}); err != nil {
		t.Fatal(err)
	}
	m.must("ip link show cni0")
	if !strings.Contains(out.String(), "pod-bridge: done (cni0 holds 10.244.7.1/24)") {
		t.Errorf("a second run printed %q", out)
	}
}

func TestPodBridgeKeepsTheBridgeWhenFlannelDoesNotFollow(t *testing.T) {
	m := newNetnsMachine(t)
	m.subnet("10.244.6.1/24")
	m.must("ip link add cni0 type bridge && ip addr add 10.244.6.1/24 dev cni0")
	cp := &scriptHost{out: map[string]string{"": nodeWithSubnet("10.244.7.0/24")}}
	b := PodBridge{ControlPlane: cp, Node: "tswk1", Every: time.Millisecond, Timeout: 50 * time.Millisecond}
	err := b.Act(context.Background(), &stage.Host{Exec: m})
	if err == nil || !strings.Contains(err.Error(), "the subnet of 10.244.7.1/24") || !strings.Contains(err.Error(), "kube-flannel") {
		t.Fatalf("got %v", err)
	}
	m.must("ip link show cni0")
}
