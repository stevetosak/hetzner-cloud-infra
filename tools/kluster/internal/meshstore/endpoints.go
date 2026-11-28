package meshstore

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/netip"
	"slices"

	"github.com/stevetosak/hetzner-cloud-infra/tools/kluster/internal/nodeset"
)

// EndpointsName is the ConfigMap of the endpoints, in Namespace: one data key
// per manual machine on a public site, its public IPv4 address. A Hetzner
// server's comes from the Hetzner API, and a machine behind NAT dials out, so
// neither has an entry. It never goes into the mesh catalog, which publishes
// Name: an endpoint shows where a site is.
const EndpointsName = "mesh-endpoints"

// sharedRange is the carrier-grade NAT range (RFC 6598): an address there
// stands behind the provider's NAT, so another site cannot dial it.
var sharedRange = netip.MustParsePrefix("100.64.0.0/10")

// EndpointStore reads and writes the public addresses the mesh dials manual
// machines at.
type EndpointStore interface {
	// All reads every endpoint by machine name. A store that does not exist
	// yet has none.
	All(ctx context.Context) (map[string]netip.Addr, error)
	// Put writes one machine's endpoint and leaves the others as they are.
	Put(ctx context.Context, name string, addr netip.Addr) error
	// Remove takes one machine's endpoint out and leaves the others; an
	// endpoint that is not there is no error.
	Remove(ctx context.Context, name string) error
}

// EndpointConfigMap is the EndpointStore in the ConfigMap
// kube-system/mesh-endpoints.
type EndpointConfigMap struct {
	Client ConfigMapClient
}

// All reads the ConfigMap.
func (s EndpointConfigMap) All(ctx context.Context) (map[string]netip.Addr, error) {
	data, _, err := s.Client.ConfigMap(ctx, Namespace, EndpointsName)
	if err != nil {
		return nil, err
	}
	endpoints := make(map[string]netip.Addr, len(data))
	for name, v := range data {
		addr, err := netip.ParseAddr(v)
		if err != nil {
			return nil, fmt.Errorf("%s/%s: the endpoint of %s: %w", Namespace, EndpointsName, name, err)
		}
		endpoints[name] = addr
	}
	return endpoints, nil
}

// Put refuses an address another site cannot dial, makes the ConfigMap on the
// first write and patches only this machine's data key.
func (s EndpointConfigMap) Put(ctx context.Context, name string, addr netip.Addr) error {
	if err := CheckEndpoint(addr); err != nil {
		return fmt.Errorf("%s/%s: the endpoint of %s: %w", Namespace, EndpointsName, name, err)
	}
	return putKey(ctx, s.Client, EndpointsName, name, addr.String())
}

// Remove removes only this machine's data key.
func (s EndpointConfigMap) Remove(ctx context.Context, name string) error {
	return removeKey(ctx, s.Client, EndpointsName, name)
}

// CheckEndpoint accepts only a public IPv4 address: the Hetzner servers dial
// their peers over IPv4, and a private, shared or special address cannot be
// reached from another site.
func CheckEndpoint(addr netip.Addr) error {
	switch {
	case !addr.Is4():
		return fmt.Errorf("%v is not an IPv4 address", addr)
	case !addr.IsGlobalUnicast() || addr.IsPrivate() || sharedRange.Contains(addr):
		return fmt.Errorf("%s is not a public address", addr)
	}
	return nil
}

// CheckEndpoints refuses an endpoint the Node set does not allow: only a manual
// machine of the mesh on a public site has one. Anyone who can write the
// ConfigMap could otherwise send a machine's peers to another address.
func CheckEndpoints(endpoints map[string]netip.Addr, m *nodeset.Mesh) error {
	var errs []error
	for _, name := range slices.Sorted(maps.Keys(endpoints)) {
		machine, declared := m.Machine(name)
		switch {
		case !declared:
			errs = append(errs, fmt.Errorf("%s/%s: %s is not a machine of the Node set's mesh; remove its data key from the ConfigMap", Namespace, EndpointsName, name))
		case machine.Provisioner != nodeset.ProvisionerManual:
			errs = append(errs, fmt.Errorf("%s/%s: %s has provisioner %s, whose address comes from its provider; remove its data key from the ConfigMap", Namespace, EndpointsName, name, machine.Provisioner))
		case machine.Site.Reach != "public":
			errs = append(errs, fmt.Errorf("%s/%s: %s stands on site %s, whose reach is %s, so it dials out and has no endpoint; remove its data key from the ConfigMap", Namespace, EndpointsName, name, machine.Site.Name, machine.Site.Reach))
		default:
			if err := CheckEndpoint(endpoints[name]); err != nil {
				errs = append(errs, fmt.Errorf("%s/%s: the endpoint of %s: %w", Namespace, EndpointsName, name, err))
			}
		}
	}
	return errors.Join(errs...)
}
