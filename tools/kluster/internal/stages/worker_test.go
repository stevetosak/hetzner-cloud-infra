package stages

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stevetosak/hetzner-cloud-infra/tools/kluster/internal/kube"
	"github.com/stevetosak/hetzner-cloud-infra/tools/kluster/internal/stage"
	"github.com/stevetosak/hetzner-cloud-infra/tools/kluster/internal/wgconf"
)

// fileHost is a scriptHost whose files can be read back.
type fileHost struct {
	scriptHost
	files map[string]string
}

func (f *fileHost) ReadFile(_ context.Context, path string) (string, error) {
	return f.files[path], nil
}

func (f *fileHost) WriteFile(ctx context.Context, path, content string, mode os.FileMode) error {
	f.ran = append(f.ran, "write "+path)
	return f.scriptHost.WriteFile(ctx, path, content, mode)
}

const hubConf = `[Interface]
Address    = 10.100.0.1/24
ListenPort = 51820
PrivateKey = HUB-PRIVATE-KEY

[Peer]
# admin-laptop
PublicKey  = laptopkey=
AllowedIPs = 10.100.0.69/32`

func newHubPeer() HubPeer {
	return HubPeer{
		Peer: wgconf.Peer{Name: "k8swk4", PublicKey: "workerkey=", AllowedIPs: "10.100.0.5/32"},
		Now:  func() time.Time { return time.Date(2026, 10, 6, 12, 0, 0, 0, time.UTC) },
	}
}

func TestHubPeerAppendsBacksUpAndSetsLive(t *testing.T) {
	fh := &fileHost{files: map[string]string{wgConf: hubConf}}
	if err := newHubPeer().Act(context.Background(), &stage.Host{Exec: fh}); err != nil {
		t.Fatal(err)
	}
	got := fh.written[wgConf]
	if !strings.HasPrefix(got, hubConf+"\n\n[Peer]\n# k8swk4\nPublicKey  = workerkey=\nAllowedIPs = 10.100.0.5/32\n") {
		t.Fatalf("the hub config was not appended to:\n%s", got)
	}
	want := []string{"cp -p " + wgConf + " " + wgConf + ".bak-kluster-20261006T120000Z", "write " + wgConf, "wg set wg0 peer workerkey= allowed-ips 10.100.0.5/32"}
	if strings.Join(fh.ran, "\n") != strings.Join(want, "\n") {
		t.Fatalf("ran %q, want %q", fh.ran, want)
	}
	for _, c := range fh.ran {
		if strings.Contains(c, "restart") {
			t.Fatalf("the hub's wg-quick was restarted: %s", c)
		}
	}
}

// A run that stopped after the write and before `wg set` writes nothing again.
func TestHubPeerResumesWithoutWritingTwice(t *testing.T) {
	once, err := wgconf.AddPeer(hubConf, newHubPeer().Peer)
	if err != nil {
		t.Fatal(err)
	}
	fh := &fileHost{files: map[string]string{wgConf: once}}
	if err := newHubPeer().Act(context.Background(), &stage.Host{Exec: fh}); err != nil {
		t.Fatal(err)
	}
	if len(fh.written) != 0 || len(fh.ran) != 1 || !strings.HasPrefix(fh.ran[0], "wg set wg0 peer workerkey=") {
		t.Fatalf("ran %q, wrote %v", fh.ran, fh.written)
	}
}

func TestHubPeerPreviewHidesTheHubKey(t *testing.T) {
	fh := &fileHost{files: map[string]string{wgConf: hubConf}}
	p, err := newHubPeer().Preview(context.Background(), &stage.Host{Exec: fh})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(p, "HUB-PRIVATE-KEY") || !strings.Contains(p, "+PublicKey  = workerkey=") {
		t.Fatalf("preview:\n%s", p)
	}
}

func TestJoinKeepsTheTokenOffCommandLines(t *testing.T) {
	const token = "abcdef.0123456789abcdef"
	cp := &scriptHost{out: map[string]string{mintJoin: "kubeadm join k8s-cp.tosak.internal:6443 --token " + token + "\nreboot"}}
	wk := &scriptHost{}
	// A second line would run something else after the join.
	if err := (Join{ControlPlane: cp, Endpoint: "k8s-cp.tosak.internal"}).Act(context.Background(), &stage.Host{Exec: wk}); err == nil {
		t.Fatal("a join command with a second line was accepted")
	}
	cp.out[mintJoin] = "kubeadm join k8s-cp.tosak.internal:6443 --token " + token + " --discovery-token-ca-cert-hash sha256:aa"
	if err := (Join{ControlPlane: cp, Endpoint: "k8s-cp.tosak.internal"}).Act(context.Background(), &stage.Host{Exec: wk}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(wk.written[joinFile], token) {
		t.Fatalf("the join command was not written to %s", joinFile)
	}
	for _, c := range append(cp.ran, wk.ran...) {
		if strings.Contains(c, token) {
			t.Fatalf("the token is on a command line: %s", c)
		}
	}
	if !strings.Contains(Join{}.run(), "trap 'rm -f "+joinFile+"' EXIT") {
		t.Fatal("the join file is not removed")
	}
	cp.out[mintJoin] = "kubeadm join 10.0.1.5:6443 --token " + token
	if err := (Join{ControlPlane: cp, Endpoint: "k8s-cp.tosak.internal"}).Act(context.Background(), &stage.Host{Exec: &scriptHost{}}); err == nil {
		t.Fatal("a join command for another endpoint was accepted")
	}
}

func TestWorkerKubePrepHoldsCNIAndResolvesTheControlPlane(t *testing.T) {
	k := KubePrep{Version: "v1.37.0", Endpoint: "k8s-cp.tosak.internal", EndpointIP: "10.0.1.5",
		Kubelet: KubeletArgs{NodeIP: "10.0.2.9", CloudProviderExternal: true}, HoldCNI: true}
	s := k.script()
	for _, want := range []string{"apt-mark hold kubelet kubeadm kubectl kubernetes-cni\n",
		"/core:/stable:/v1.37/deb/", "kubelet='1.37.0-*' kubeadm='1.37.0-*' kubectl='1.37.0-*'", "'10.0.1.5  k8s-cp.tosak.internal'", "--node-ip=10.0.2.9 "} {
		if !strings.Contains(s, want) {
			t.Errorf("script lacks %q", want)
		}
	}
	cmds := map[string]string{}
	for _, c := range k.checks() {
		cmds[c.name] = c.cmd
	}
	held := cmds["held"]
	if !strings.Contains(held, "'kubelet|kubeadm|kubectl|kubernetes-cni')\" = 4") {
		t.Fatalf("held check: %s", held)
	}
	// A host on another patch must not pass the probe: v1.37.1 is not v1.37.0.
	if !strings.Contains(cmds["kubelet"], `grep -qx 'Kubernetes v1\.37\.0'`) {
		t.Fatalf("kubelet check does not match the exact patch: %s", cmds["kubelet"])
	}
}

func TestBaseHostWithoutCNIPlugins(t *testing.T) {
	b := BaseHost{User: "tosak", Containerd: "2.2.0", Runc: "1.4.0"}
	if strings.Contains(b.script(), "cni-plugins") {
		t.Fatal("the Worker script still downloads the CNI plugin tarball")
	}
	for _, c := range b.checks() {
		if c.name == "cni-plugins" {
			t.Fatal("the Worker probe still checks the CNI plugin tarball")
		}
	}
	b.CNIPlugins = "1.9.0"
	if !strings.Contains(b.script(), "cni-plugins-linux-amd64-v1.9.0.tgz") {
		t.Fatal("the Control Plane script lost the CNI plugin tarball")
	}
}

func TestNodeReadyStatus(t *testing.T) {
	n := NodeReady{Node: "k8swk4", InternalIP: "10.0.2.9", ProviderID: "hcloud://42"}
	good := kube.Node{Name: "k8swk4", Ready: true, InternalIP: "10.0.2.9", ProviderID: "hcloud://42"}
	if st := n.status(good); !st.Done {
		t.Fatalf("good Node not done: %+v", st)
	}
	tainted := good
	tainted.Uninitialized = true
	if st := n.status(tainted); st.Done || st.Detail != "not yet: initialized" {
		t.Fatalf("tainted Node: %+v", st)
	}
	public := good
	public.InternalIP = "203.0.113.9"
	if st := n.status(public); st.Done {
		t.Fatal("a Node on its public address is done")
	}
}

// A machine outside Hetzner is ready on its mesh address with the providerID
// its own kubelet set, and the labels it registered.
func TestNodeReadyStatusOfAMachineOutsideHetzner(t *testing.T) {
	exclude := "node.kubernetes.io/exclude-from-external-load-balancers"
	n := NodeReady{Node: "tswk1", InternalIP: "10.101.1.1", ProviderID: "kluster://ts1/tswk1", Labels: map[string]string{exclude: "true"}}
	good := kube.Node{Name: "tswk1", Ready: true, InternalIP: "10.101.1.1", ProviderID: "kluster://ts1/tswk1",
		Labels: map[string]string{exclude: "true", "kubernetes.io/hostname": "tswk1"}}
	if st := n.status(good); !st.Done || st.Detail != "Ready, 10.101.1.1, kluster://ts1/tswk1" {
		t.Fatalf("good Node: %+v", st)
	}
	unlabelled := good
	unlabelled.Labels = map[string]string{}
	if st := n.status(unlabelled); st.Done || st.Detail != "not yet: label "+exclude+"=true" {
		t.Fatalf("a Node without the label: %+v", st)
	}
	hetzner := good
	hetzner.ProviderID = "hcloud://42"
	if st := n.status(hetzner); st.Done {
		t.Fatal("a Node with another providerID is done")
	}
}

func TestAtNamesAnotherRunbook(t *testing.T) {
	s := At(PrivateNetwork{}, "docs/runbook/workers.md#3-base-host-setup")
	if s.Runbook() != "docs/runbook/workers.md#3-base-host-setup" || s.Name() != "private-network" {
		t.Fatalf("got %s %s", s.Name(), s.Runbook())
	}
}

// The Hetzner line is what every live node's /etc/default/kubelet holds: a
// change to it would fail the Probe on every live node.
func TestKubeletArgsOfAHetznerServerStayTheLiveLine(t *testing.T) {
	got := KubeletArgs{NodeIP: "10.0.2.9", CloudProviderExternal: true}.String()
	if want := "KUBELET_EXTRA_ARGS=--node-ip=10.0.2.9 --cloud-provider=external"; got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
}

func TestKubeletArgsOfAMachineOutsideHetzner(t *testing.T) {
	got := KubeletArgs{
		NodeIP:     "10.101.1.1",
		ProviderID: "kluster://ts1/tswk1",
		Taints:     []string{"tosak.net/reliability=best-effort:NoSchedule"},
		Labels:     []string{"node.kubernetes.io/exclude-from-external-load-balancers=true"},
		ResolvConf: ManualResolvConf,
	}.String()
	want := "KUBELET_EXTRA_ARGS=--node-ip=10.101.1.1 --provider-id=kluster://ts1/tswk1 " +
		"--register-with-taints=tosak.net/reliability=best-effort:NoSchedule " +
		"--node-labels=node.kubernetes.io/exclude-from-external-load-balancers=true " +
		"--resolv-conf=/etc/kluster/resolv.conf"
	if got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
	if strings.Contains(got, "cloud-provider") {
		t.Error("a machine outside Hetzner must not wait for a cloud controller")
	}
}

// A Hetzner server gives the user root's key; a machine the operator
// installed keeps the login user's own key and never reads root's.
func TestBaseHostKeys(t *testing.T) {
	hetzner := BaseHost{User: "tosak"}
	if !strings.Contains(hetzner.script(), "install -m 600 -o tosak -g tosak /root/.ssh/authorized_keys /home/tosak/.ssh/authorized_keys\necho 'tosak ALL=(ALL) NOPASSWD:ALL'") {
		t.Errorf("the Hetzner script lost root's key:\n%s", hetzner.script())
	}
	if c := hetzner.keysCheck(); c.cmd != "cmp -s /root/.ssh/authorized_keys /home/tosak/.ssh/authorized_keys" {
		t.Errorf("Hetzner check: %s", c.cmd)
	}
	manual := BaseHost{User: "tosak", KeepUserKeys: true}
	if strings.Contains(manual.script(), "/root/.ssh") {
		t.Errorf("the manual script touches root's keys:\n%s", manual.script())
	}
	if c := manual.keysCheck(); c.cmd != "[ -s /home/tosak/.ssh/authorized_keys ]" {
		t.Errorf("manual check: %s", c.cmd)
	}
}
