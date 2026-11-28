package meshstore

import (
	"context"
	"net/netip"
	"slices"
	"strings"
	"testing"

	"github.com/stevetosak/hetzner-cloud-infra/tools/kluster/internal/nodeset"
)

// endpointMesh has a Hetzner server, a manual machine behind NAT and one on a
// public site.
const endpointMesh = `sites:
  hel1: {provider: hcloud, reliability: high, reach: public, meshSubnet: 10.101.0.0/24}
  ts1: {provider: self-hosted, reliability: best-effort, reach: nat, meshSubnet: 10.101.1.0/24}
  de1: {provider: ovhcloud, reliability: high, reach: public, meshSubnet: 10.101.2.0/24}
machines:
  k8s-cp: {site: hel1, provisioner: hcloud, meshAddress: 10.101.0.1}
  ts1-wk1: {site: ts1, provisioner: manual, meshAddress: 10.101.1.1}
  de1-wk1: {site: de1, provisioner: manual, meshAddress: 10.101.2.1}
`

func TestEndpointsPutThenAll(t *testing.T) {
	f := &fakeCluster{}
	s := EndpointConfigMap{Client: f}
	ctx := context.Background()
	if err := s.Put(ctx, "de1-wk1", netip.MustParseAddr("203.0.113.7")); err != nil {
		t.Fatal(err)
	}
	if f.creates != 1 {
		t.Errorf("creates %d, want the ConfigMap made on the first write", f.creates)
	}
	if err := s.Put(ctx, "de1-wk2", netip.MustParseAddr("203.0.113.8")); err != nil {
		t.Fatal(err)
	}
	if f.creates != 1 || !slices.Equal(f.patches, []string{"de1-wk1", "de1-wk2"}) {
		t.Errorf("creates %d, patches %v: a later write patches only its own key", f.creates, f.patches)
	}
	got, err := s.All(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got["de1-wk1"] != netip.MustParseAddr("203.0.113.7") {
		t.Errorf("All %v", got)
	}
	for _, name := range f.names {
		if name != EndpointsName {
			t.Fatalf("a call named ConfigMap %q, want only %s: the endpoints stay out of %s", name, EndpointsName, Name)
		}
	}
}

func TestEndpointsAllOfNoConfigMap(t *testing.T) {
	got, err := EndpointConfigMap{Client: &fakeCluster{}}.All(context.Background())
	if err != nil || len(got) != 0 {
		t.Errorf("got %v, %v; want no endpoint", got, err)
	}
}

func TestEndpointsAllRefusesAMalformedValue(t *testing.T) {
	f := &fakeCluster{exists: true, data: map[string]string{"de1-wk1": "not an address"}}
	if _, err := (EndpointConfigMap{Client: f}).All(context.Background()); err == nil || !strings.Contains(err.Error(), "the endpoint of de1-wk1") {
		t.Fatalf("got %v", err)
	}
}

func TestEndpointsPutRefusesAnAddressNoSiteCanDial(t *testing.T) {
	f := &fakeCluster{}
	err := EndpointConfigMap{Client: f}.Put(context.Background(), "de1-wk1", netip.MustParseAddr("192.168.1.251"))
	if err == nil || !strings.Contains(err.Error(), "is not a public address") {
		t.Fatalf("got %v", err)
	}
	if f.creates != 0 || len(f.patches) != 0 {
		t.Error("a refused endpoint was written")
	}
}

func TestEndpointsRemove(t *testing.T) {
	f := &fakeCluster{exists: true, data: map[string]string{"de1-wk1": "203.0.113.7", "de1-wk2": "203.0.113.8"}}
	s := EndpointConfigMap{Client: f}
	ctx := context.Background()
	if err := s.Remove(ctx, "de1-wk1"); err != nil {
		t.Fatal(err)
	}
	if err := s.Remove(ctx, "de1-wk1"); err != nil {
		t.Fatalf("an endpoint that is not there: %v", err)
	}
	if !slices.Equal(f.removes, []string{"de1-wk1"}) || len(f.data) != 1 {
		t.Errorf("removes %v, data %v", f.removes, f.data)
	}
	if err := (EndpointConfigMap{Client: &fakeCluster{}}).Remove(ctx, "de1-wk1"); err != nil {
		t.Errorf("no ConfigMap: %v", err)
	}
}

func TestCheckEndpoint(t *testing.T) {
	for addr, want := range map[string]string{
		"203.0.113.7":   "",
		"51.75.10.20":   "",
		"192.168.1.251": "is not a public address",
		"10.0.1.5":      "is not a public address",
		"172.16.0.1":    "is not a public address",
		"100.64.0.1":    "is not a public address",
		"127.0.0.1":     "is not a public address",
		"169.254.0.1":   "is not a public address",
		"0.0.0.0":       "is not a public address",
		"224.0.0.1":     "is not a public address",
		"2001:db8::1":   "is not an IPv4 address",
	} {
		err := CheckEndpoint(netip.MustParseAddr(addr))
		if (want == "") != (err == nil) || err != nil && !strings.Contains(err.Error(), want) {
			t.Errorf("%s: got %v, want %q", addr, err, want)
		}
	}
	if err := CheckEndpoint(netip.Addr{}); err == nil {
		t.Error("the zero address passed")
	}
}

func TestCheckEndpoints(t *testing.T) {
	set, err := nodeset.Parse("test.yaml", []byte(endpointMesh))
	if err != nil {
		t.Fatal(err)
	}
	m := set.Mesh()
	public := netip.MustParseAddr("203.0.113.7")
	if err := CheckEndpoints(map[string]netip.Addr{"de1-wk1": public}, m); err != nil {
		t.Errorf("a manual machine on a public site: %v", err)
	}
	if err := CheckEndpoints(nil, m); err != nil {
		t.Errorf("no endpoint: %v", err)
	}
	for name, c := range map[string]struct {
		endpoints map[string]netip.Addr
		want      string
	}{
		"undeclared":    {map[string]netip.Addr{"de1-wk9": public}, "de1-wk9 is not a machine of the Node set's mesh"},
		"hetzner":       {map[string]netip.Addr{"k8s-cp": public}, "k8s-cp has provisioner hcloud"},
		"behind NAT":    {map[string]netip.Addr{"ts1-wk1": public}, "ts1-wk1 stands on site ts1, whose reach is nat"},
		"private value": {map[string]netip.Addr{"de1-wk1": netip.MustParseAddr("10.0.0.7")}, "the endpoint of de1-wk1: 10.0.0.7 is not a public address"},
	} {
		t.Run(name, func(t *testing.T) {
			if err := CheckEndpoints(c.endpoints, m); err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("got %v, want %q", err, c.want)
			}
		})
	}
}
