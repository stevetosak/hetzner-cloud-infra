package cmd

import (
	"bytes"
	"context"
	"net/netip"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/stevetosak/hetzner-cloud-infra/tools/kluster/internal/kube"
	"github.com/stevetosak/hetzner-cloud-infra/tools/kluster/internal/meshstore"
	"github.com/stevetosak/hetzner-cloud-infra/tools/kluster/internal/nodeset"
)

const manualNodeSet = meshNodeSet + "  tswk1: {site: ts1, provisioner: manual, meshAddress: 10.101.1.1}\n"

func TestProvisionerFor(t *testing.T) {
	set := parseMeshSet(t, manualNodeSet)
	for _, c := range []struct {
		name, asked, want, err string
	}{
		{"tswk1", "", "manual", ""},
		{"tswk1", "manual", "manual", ""},
		{"k8swk1", "", "hcloud", ""},
		{"k8swk4", "", "hcloud", ""},
		{"tswk2", "manual", "manual", ""},
		{"tswk1", "hcloud", "", "declares tswk1 with provisioner manual, not hcloud"},
		{"tswk2", "ovh", "", `provisioner "ovh" is not one of [hcloud manual]`},
	} {
		p, kind, err := provisionerFor(set, c.name, c.asked)
		if c.err != "" {
			if err == nil || !strings.Contains(err.Error(), c.err) {
				t.Errorf("%s %q: got %v, want %q", c.name, c.asked, err, c.err)
			}
			continue
		}
		if err != nil || kind != c.want || p != provisioners[c.want] {
			t.Errorf("%s %q: got %s, %v; want %s", c.name, c.asked, kind, err, c.want)
		}
	}
}

func TestAddFlagsBelongToOneProvisioner(t *testing.T) {
	for _, c := range []struct {
		f    addFlags
		kind string
		err  string
	}{
		{addFlags{serverType: "cpx22"}, "hcloud", ""},
		{addFlags{site: "ts1", bootstrap: "192.168.1.5", hostKey: "SHA256:x"}, "manual", ""},
		{addFlags{serverType: "cpx22"}, "manual", "--server-type: not a flag of provisioner manual"},
		{addFlags{site: "ts1", hostKey: "SHA256:x"}, "hcloud", "--host-key, --site: not a flag of provisioner hcloud"},
		{addFlags{bootstrap: "203.0.113.7", endpoint: "203.0.113.7"}, "manual", ""},
		{addFlags{endpoint: "203.0.113.7"}, "hcloud", "--endpoint: not a flag of provisioner hcloud"},
	} {
		err := c.f.check(c.kind)
		if (c.err == "") != (err == nil) || err != nil && !strings.Contains(err.Error(), c.err) {
			t.Errorf("%+v as %s: got %v, want %q", c.f, c.kind, err, c.err)
		}
	}
}

func TestManualEndpoint(t *testing.T) {
	nat := nodeset.Site{Name: "ts1", Reach: "nat"}
	public := nodeset.Site{Name: "de1", Reach: "public"}
	for name, c := range map[string]struct {
		site                nodeset.Site
		endpoint, bootstrap string
		want, err           string
	}{
		"NAT, none":                  {site: nat, bootstrap: "192.168.1.251"},
		"NAT refuses --endpoint":     {site: nat, endpoint: "203.0.113.7", err: "site ts1 has reach nat, so its machines dial out"},
		"public from --endpoint":     {site: public, endpoint: "203.0.113.7", bootstrap: "203.0.113.9", want: "203.0.113.7"},
		"public from --bootstrap":    {site: public, bootstrap: "203.0.113.9", want: "203.0.113.9"},
		"public, a resumed run":      {site: public},
		"public, a LAN bootstrap":    {site: public, bootstrap: "192.168.1.20", err: "--bootstrap 192.168.1.20 cannot be the endpoint of a machine on public site de1"},
		"public, a private endpoint": {site: public, endpoint: "10.0.0.7", err: "--endpoint: 10.0.0.7 is not a public address"},
		"public, no address":         {site: public, endpoint: "vps.example", err: `--endpoint "vps.example" is not an IP address`},
		"public, a bad bootstrap":    {site: public, bootstrap: "nonsense"},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := manualEndpoint(c.site, c.endpoint, c.bootstrap)
			if c.err != "" {
				if err == nil || !strings.Contains(err.Error(), c.err) {
					t.Fatalf("got %v, %v; want %q", got, err, c.err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if c.want == "" && got.IsValid() || c.want != "" && got != netip.MustParseAddr(c.want) {
				t.Errorf("got %v, want %q", got, c.want)
			}
		})
	}
}

func TestCheckEndpointKnown(t *testing.T) {
	m := nodeset.Machine{Name: "de1-wk1", Site: nodeset.Site{Name: "de1", Reach: "public"}}
	given := netip.MustParseAddr("203.0.113.7")
	if err := checkEndpointKnown(m, given, nil); err != nil {
		t.Errorf("given by the run: %v", err)
	}
	if err := checkEndpointKnown(m, netip.Addr{}, map[string]netip.Addr{"de1-wk1": given}); err != nil {
		t.Errorf("held by the store: %v", err)
	}
	if err := checkEndpointKnown(m, netip.Addr{}, nil); err == nil || !strings.Contains(err.Error(), "kube-system/mesh-endpoints holds no endpoint for it") {
		t.Errorf("neither: %v", err)
	}
	nat := nodeset.Machine{Name: "ts1-wk1", Site: nodeset.Site{Name: "ts1", Reach: "nat"}}
	if err := checkEndpointKnown(nat, netip.Addr{}, nil); err != nil {
		t.Errorf("a machine behind NAT needs none: %v", err)
	}
}

func TestPutEndpoint(t *testing.T) {
	ctx := context.Background()
	addr := netip.MustParseAddr("203.0.113.7")
	store := &fakeEndpointStore{endpoints: map[string]netip.Addr{}}
	var out bytes.Buffer
	if err := putEndpoint(ctx, store, "de1-wk1", netip.Addr{}, &out); err != nil || len(store.puts) != 0 {
		t.Fatalf("no endpoint given: %v, puts %v", err, store.puts)
	}
	if err := putEndpoint(ctx, store, "de1-wk1", addr, &out); err != nil {
		t.Fatal(err)
	}
	if err := putEndpoint(ctx, store, "de1-wk1", addr, &out); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(store.puts, []string{"de1-wk1"}) || store.endpoints["de1-wk1"] != addr {
		t.Errorf("puts %v, endpoints %v: an unchanged endpoint is written once", store.puts, store.endpoints)
	}
	if !strings.Contains(out.String(), "[de1-wk1] wrote its endpoint 203.0.113.7 to kube-system/mesh-endpoints") {
		t.Errorf("output:\n%s", out.String())
	}
}

func TestCheckMeshMembers(t *testing.T) {
	m := parseMeshSet(t, manualNodeSet).Mesh()
	joined := map[string]meshstore.Entry{"k8s-cp": {}, "k8swk1": {}, "k8swk2": {}}
	nodes := func(names ...string) []kube.Node {
		var n []kube.Node
		for _, name := range names {
			n = append(n, kube.Node{Name: name})
		}
		return n
	}
	if err := checkMeshMembers(nodes("k8s-cp", "k8swk1", "k8swk2", "tswk1"), m, joined, "tswk1"); err != nil {
		t.Errorf("every other Node joined: %v", err)
	}
	notJoined := map[string]meshstore.Entry{"k8s-cp": {}, "k8swk1": {}}
	err := checkMeshMembers(nodes("k8s-cp", "k8swk1", "k8swk2", "k8swk3"), m, notJoined, "tswk1")
	if err == nil || !strings.Contains(err.Error(), "the Nodes [k8swk2 k8swk3] have not joined the mesh") {
		t.Errorf("a Node not joined and one not declared: %v", err)
	}
}

func TestCheckOwnNode(t *testing.T) {
	m, _ := parseMeshSet(t, manualNodeSet).Mesh().Machine("tswk1")
	if err := checkOwnNode([]kube.Node{{Name: "tswk1", ProviderID: "kluster://ts1/tswk1"}}, m); err != nil {
		t.Errorf("its own Node: %v", err)
	}
	if err := checkOwnNode([]kube.Node{{Name: "tswk1", ProviderID: "hcloud://42"}}, m); err == nil {
		t.Error("a Hetzner Node by the machine's name passed")
	}
}

func TestManualKubelet(t *testing.T) {
	m, _ := parseMeshSet(t, manualNodeSet).Mesh().Machine("tswk1")
	got := manualKubelet(m).String()
	want := "KUBELET_EXTRA_ARGS=--node-ip=10.101.1.1 --provider-id=kluster://ts1/tswk1 " +
		"--register-with-taints=tosak.net/reliability=best-effort:NoSchedule " +
		"--node-labels=node.kubernetes.io/exclude-from-external-load-balancers=true " +
		"--resolv-conf=/etc/kluster/resolv.conf"
	if got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
	m.Site.Reliability = "high"
	if k := manualKubelet(m); len(k.Taints) != 0 {
		t.Errorf("a machine of high reliability registers taints %v", k.Taints)
	}
}

// The manual release is the Hetzner image's: the packages kluster pins are
// built for one release.
func TestManualReleaseIsTheWorkerImages(t *testing.T) {
	b, err := os.ReadFile("../../../infra/workers/variables.tf")
	if err != nil {
		t.Fatal(err)
	}
	image := regexp.MustCompile(`(?s)variable "image" \{.*?default\s*=\s*"ubuntu-([0-9.]+)"`).FindSubmatch(b)
	if image == nil || string(image[1]) != manualRelease {
		t.Fatalf("infra/workers image %q, manualRelease %s", image, manualRelease)
	}
}

func TestFingerprintShape(t *testing.T) {
	good := "SHA256:" + strings.Repeat("A", 43)
	for v, want := range map[string]bool{good: true, "SHA256:abc": false, "MD5:" + strings.Repeat("a", 43): false, good + " root@x": false} {
		if fingerprint.MatchString(v) != want {
			t.Errorf("%q matched %v", v, !want)
		}
	}
}
