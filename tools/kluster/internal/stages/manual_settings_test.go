package stages

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stevetosak/hetzner-cloud-infra/tools/kluster/internal/local"
	"github.com/stevetosak/hetzner-cloud-infra/tools/kluster/internal/stage"
)

// The pods' resolver file holds the given servers and nothing a site could
// add: no search line and no other server.
func TestManualResolvConfHoldsOnlyTheNameservers(t *testing.T) {
	got := ManualNodeSettings{Nameservers: []string{"1.1.1.1", "9.9.9.9"}}.ResolvConf()
	var directives []string
	for _, l := range strings.Split(strings.TrimSpace(got), "\n") {
		if !strings.HasPrefix(l, "#") {
			directives = append(directives, l)
		}
	}
	if want := []string{"nameserver 1.1.1.1", "nameserver 9.9.9.9"}; strings.Join(directives, "\n") != strings.Join(want, "\n") {
		t.Errorf("got directives %q, want %q", directives, want)
	}
	if !strings.HasPrefix(got, klusterMark) {
		t.Errorf("the file does not start with %q:\n%s", klusterMark, got)
	}
}

// The script and the Probe in real bash under a temporary root: a new
// machine is not done, the script makes it done, and a second run changes
// nothing.
func TestManualNodeSettingsInBash(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	s := ManualNodeSettings{Nameservers: []string{"1.1.1.1", "9.9.9.9"}, root: root}
	h := &stage.Host{Exec: local.Exec{}}
	if st, err := s.Probe(ctx, h); err != nil || st.Done {
		t.Fatalf("a new machine: got %+v, %v; want not done", st, err)
	}
	for run := 1; run <= 2; run++ {
		if out, err := (local.Exec{}).Run(ctx, strict+s.script()); err != nil {
			t.Fatalf("run %d: %v\n%s", run, err, out)
		}
		if st, err := s.Probe(ctx, h); err != nil || !st.Done {
			t.Fatalf("run %d: got %+v, %v; want done", run, st, err)
		}
	}
	got, err := os.ReadFile(filepath.Join(root, ManualResolvConf))
	if err != nil || string(got) != s.ResolvConf() {
		t.Errorf("resolv.conf: %q, %v", got, err)
	}
	// Another set of servers is a change the Probe sees.
	other := ManualNodeSettings{Nameservers: []string{"8.8.8.8"}, root: root}
	if st, _ := other.Probe(ctx, h); st.Done || !strings.Contains(st.Detail, "resolv-conf") {
		t.Errorf("other servers: got %+v, want resolv-conf not yet", st)
	}
}

// An operator's own cloud-init.disabled is kept as it is: the Stage counts
// it, and manual-leave does not remove it.
func TestManualNodeSettingsKeepsTheOperatorsCloudInitOff(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	off := filepath.Join(root, cloudInitDisabled)
	if err := os.MkdirAll(filepath.Dir(off), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(off, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	s := ManualNodeSettings{Nameservers: []string{"1.1.1.1"}, root: root}
	if out, err := (local.Exec{}).Run(ctx, strict+s.script()); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if b, _ := os.ReadFile(off); len(b) != 0 {
		t.Errorf("the operator's file was written over:\n%s", b)
	}
	leave := strings.ReplaceAll(manualSettingsLeave(), cloudInitDisabled, off)
	leave = strings.ReplaceAll(leave, ManualResolvConf, filepath.Join(root, ManualResolvConf))
	if out, err := (local.Exec{}).Run(ctx, strict+leave); err != nil {
		t.Fatalf("leave: %v\n%s", err, out)
	}
	if _, err := os.Stat(off); err != nil {
		t.Errorf("manual-leave removed the operator's file: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, ManualResolvConf)); !os.IsNotExist(err) {
		t.Errorf("manual-leave kept the resolver file: %v", err)
	}
}

// manual-leave removes kluster's own cloud-init.disabled, so cloud-init runs
// again as after the install.
func TestManualLeaveTurnsCloudInitBackOn(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	s := ManualNodeSettings{Nameservers: []string{"1.1.1.1"}, root: root}
	if out, err := (local.Exec{}).Run(ctx, strict+s.script()); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	off := filepath.Join(root, cloudInitDisabled)
	leave := strings.ReplaceAll(manualSettingsLeave(), cloudInitDisabled, off)
	leave = strings.ReplaceAll(leave, ManualResolvConf, filepath.Join(root, ManualResolvConf))
	for run := 1; run <= 2; run++ {
		if out, err := (local.Exec{}).Run(ctx, strict+leave); err != nil {
			t.Fatalf("run %d: %v\n%s", run, err, out)
		}
	}
	if _, err := os.Stat(off); !os.IsNotExist(err) {
		t.Errorf("cloud-init stays off after manual-leave: %v", err)
	}
	if !strings.Contains(ManualLeave{}.script(), manualSettingsLeave()) {
		t.Error("manual-leave does not undo manual-node-settings")
	}
}

func TestManualNodeSettingsRefusesNoNameservers(t *testing.T) {
	err := ManualNodeSettings{}.Act(context.Background(), &stage.Host{Exec: local.Exec{}})
	if err == nil || !strings.Contains(err.Error(), "no nameservers") {
		t.Errorf("got %v", err)
	}
}
