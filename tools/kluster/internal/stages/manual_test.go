package stages

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stevetosak/hetzner-cloud-infra/tools/kluster/internal/stage"
)

// The Stage manual-check in real bash, with hostname and dpkg stubbed: the laptop's
// own release passes, and each other fact fails by its name.
func TestManualCheckInBash(t *testing.T) {
	release := laptopRelease(t)
	ctx := context.Background()
	for _, c := range []struct {
		name, host, arch, release, detail string
	}{
		{"fits", "tswk1", "amd64", release, ""},
		{"hostname", "ubuntu", "amd64", release, "not yet: hostname tswk1"},
		{"arch", "tswk1", "arm64", release, "not yet: amd64"},
		{"release", "tswk1", "amd64", "20.04", "not yet: ubuntu 20.04"},
	} {
		t.Run(c.name, func(t *testing.T) {
			sh := stubbedCommands(t, map[string]string{"hostname": "echo " + c.host, "dpkg": "echo " + c.arch})
			st, err := ManualCheck{Node: "tswk1", Release: c.release, ClusterCA: "x"}.Probe(ctx, &stage.Host{Exec: sh})
			if err != nil {
				t.Fatal(err)
			}
			if c.detail == "" && !st.Done || c.detail != "" && st.Detail != c.detail {
				t.Errorf("got %+v, want %q", st, c.detail)
			}
		})
	}
}

func laptopRelease(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile("/etc/os-release")
	if err != nil {
		t.Skip("no /etc/os-release")
	}
	for _, line := range strings.Split(string(b), "\n") {
		if v, ok := strings.CutPrefix(line, "VERSION_ID="); ok {
			if !strings.Contains(string(b), "\nID=ubuntu\n") {
				t.Skip("not Ubuntu")
			}
			return strings.Trim(v, `"`)
		}
	}
	t.Skip("no VERSION_ID")
	return ""
}

// stubbedCommands is real bash with the given commands stubbed first on PATH.
func stubbedCommands(t *testing.T, stubs map[string]string) stubbedBash {
	t.Helper()
	dir := t.TempDir()
	for name, body := range stubs {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/usr/bin/env bash\n"+body+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return stubbedBash{dir: dir}
}

// A machine without a CA, or with the cluster's, passes; one that holds
// another cluster's CA does not.
func TestManualCheckClusterCAInBash(t *testing.T) {
	dir := t.TempDir()
	ca := filepath.Join(dir, "ca.crt")
	sum := sha256.Sum256([]byte("cluster CA\n"))
	ours := hex.EncodeToString(sum[:])
	sh := stubbedCommands(t, nil)
	ctx := context.Background()
	holds := func() bool {
		_, err := sh.Run(ctx, caCheck(ca, ours))
		return err == nil
	}
	if !holds() {
		t.Error("a machine with no CA failed")
	}
	if err := os.WriteFile(ca, []byte("cluster CA\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !holds() {
		t.Error("the cluster's own CA failed")
	}
	if err := os.WriteFile(ca, []byte("rehearsal CA\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if holds() {
		t.Error("another cluster's CA passed")
	}
}

func TestManualCheckActRefusesWithWhatIsMissing(t *testing.T) {
	sh := &scriptHost{out: map[string]string{"if ! ": "hostname tswk1\namd64"}}
	err := ManualCheck{Node: "tswk1", Release: "24.04"}.Act(context.Background(), &stage.Host{Exec: sh})
	if err == nil || !strings.Contains(err.Error(), "it lacks hostname tswk1, amd64") {
		t.Fatalf("got %v", err)
	}
	for _, cmd := range sh.ran {
		if !strings.HasPrefix(cmd, "if ! ") {
			t.Errorf("the check ran %q", cmd)
		}
	}
}

// registration is a Node that exists once the machine's kubelet restarted.
type registration struct{ registered bool }

// kubeletMachine records its commands; a kubelet restart registers the Node.
type kubeletMachine struct {
	scriptHost
	r *registration
}

func (m *kubeletMachine) Run(ctx context.Context, cmd string) (string, error) {
	if cmd == "systemctl restart kubelet" {
		m.r.registered = true
	}
	return m.scriptHost.Run(ctx, cmd)
}

// registrationCP answers the Node list from the registration.
type registrationCP struct {
	scriptHost
	r *registration
}

func (c *registrationCP) Run(context.Context, string) (string, error) {
	if c.r.registered {
		return `{"items":[{"metadata":{"name":"tswk1"}}]}`, nil
	}
	return `{"items":[{"metadata":{"name":"k8s-cp"}}]}`, nil
}

func TestNodeRegisteredRestartsTheKubeletOnlyWhenTheNodeIsGone(t *testing.T) {
	r := &registration{}
	machine := &kubeletMachine{r: r}
	n := NodeRegistered{ControlPlane: &registrationCP{r: r}, Node: "tswk1", Every: time.Millisecond, Timeout: time.Second}
	h := &stage.Host{Name: "tswk1", Exec: machine}
	opts := stage.Options{Apply: true, Out: &strings.Builder{}}
	if err := stage.Run(context.Background(), []stage.Stage{n}, h, opts); err != nil {
		t.Fatal(err)
	}
	if strings.Join(machine.ran, "\n") != "systemctl restart kubelet" {
		t.Errorf("the machine ran %q", machine.ran)
	}
	machine.ran = nil
	if err := stage.Run(context.Background(), []stage.Stage{n}, h, opts); err != nil {
		t.Fatal(err)
	}
	if len(machine.ran) != 0 {
		t.Errorf("a registered Node restarted the kubelet: %q", machine.ran)
	}
}

func TestNodeRegisteredTimesOut(t *testing.T) {
	cp := &scriptHost{out: map[string]string{"": `{"items":[]}`}}
	n := NodeRegistered{ControlPlane: cp, Node: "tswk1", Every: time.Millisecond, Timeout: 20 * time.Millisecond}
	err := n.Act(context.Background(), &stage.Host{Exec: &scriptHost{}})
	if err == nil || !strings.Contains(err.Error(), "did not register") {
		t.Fatalf("got %v", err)
	}
}

func TestSiteFirewallScript(t *testing.T) {
	s := SiteFirewall{}.script()
	check := strings.Index(s, "nft -c -f "+siteFirewallFile)
	enable := strings.Index(s, "systemctl enable "+siteFirewallUnit)
	if check < 0 || enable < 0 || check > enable {
		t.Errorf("the rules are not checked before the unit is enabled:\n%s", s)
	}
	if strings.Contains(s, "flush ruleset") || strings.Contains(siteFirewallService, "flush") {
		t.Error("the firewall flushes rules that are not its own")
	}
	if strings.Contains(SiteFirewall{}.File(), "dport 51821") {
		t.Error("a NAT machine opens the mesh port")
	}
	if !strings.Contains(SiteFirewall{Public: true}.File(), "\t\tudp dport 51821 accept\n") {
		t.Error("a public machine does not open the mesh port")
	}
	if (SiteFirewall{}).hash() == (SiteFirewall{Public: true}).hash() {
		t.Error("two rule sets have one hash")
	}
}

// manual-reset clears what kubeadm reset leaves of the pod network, and deletes
// an interface only when it is there, so a second run passes under set -e.
func TestManualResetScript(t *testing.T) {
	s := ManualReset{}.script()
	reset := strings.Index(s, "kubeadm reset -f")
	for _, want := range []string{"rm -rf /etc/cni/net.d /var/lib/cni /run/flannel",
		"if ip link show cni0 >/dev/null 2>&1; then ip link delete cni0; fi",
		"if ip link show flannel.1 >/dev/null 2>&1; then ip link delete flannel.1; fi"} {
		if at := strings.Index(s, want); at < reset || reset < 0 {
			t.Errorf("missing, or before kubeadm reset: %q\n%s", want, s)
		}
	}
	syntaxCheck(t, s)
}

// The machine's session runs over wg-mesh: only the timer deletes the
// interface, after the site firewall and the key are gone.
func TestManualLeaveTakesWgMeshDownLast(t *testing.T) {
	s := ManualLeave{}.script()
	timer := strings.Index(s, "systemd-run")
	if timer < 0 {
		t.Fatalf("no timer:\n%s", s)
	}
	for _, before := range []string{"nft delete table inet kluster_site", "rm -f " + siteFirewallFile, "systemctl disable " + meshUnit, "rm -f " + meshConf} {
		if at := strings.Index(s, before); at < 0 || at > timer {
			t.Errorf("%q is missing or after the timer", before)
		}
	}
	if strings.Count(s, "ip link delete "+"wg-mesh") != 1 || strings.Index(s, "ip link delete wg-mesh") < timer {
		t.Errorf("wg-mesh is deleted outside the timer:\n%s", s)
	}
	if strings.Contains(s, "flush ruleset") {
		t.Error("manual-leave flushes rules that are not kluster's")
	}
	syntaxCheck(t, s)
}

// The Probe right after manual-leave runs while wg-mesh still carries the
// session: a pending timer counts as down, and an interface with no timer
// does not.
func TestManualLeaveProbeInBash(t *testing.T) {
	ctx := context.Background()
	for _, c := range []struct {
		name, ip, timer string
		going           bool
	}{
		{"link up, timer pending", "exit 0", "exit 0", true},
		{"link up, no timer", "exit 0", "exit 3", false},
		{"link gone", "exit 1", "exit 3", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			sh := stubbedCommands(t, map[string]string{
				"ip":        c.ip,
				"nft":       "exit 1",
				"systemctl": `case "$*" in *` + meshDownUnit + `.timer*) ` + c.timer + ` ;; *) exit 1 ;; esac`,
			})
			st, err := ManualLeave{}.Probe(ctx, &stage.Host{Exec: sh})
			if err != nil {
				t.Fatal(err)
			}
			if failed := strings.Contains(st.Detail, "not yet") && strings.Contains(st.Detail, "mesh-going-down"); failed == c.going {
				t.Errorf("got %+v, want mesh-going-down passing %v", st, c.going)
			}
		})
	}
}

// syntaxCheck parses a script with bash -n under the header runScript adds.
func syntaxCheck(t *testing.T, script string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "s.sh")
	if err := os.WriteFile(path, []byte(strict+script), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("bash", "-n", path).CombinedOutput(); err != nil {
		t.Fatalf("bash -n: %v\n%s", err, out)
	}
}
