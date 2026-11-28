package stages

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"

	"github.com/stevetosak/hetzner-cloud-infra/tools/kluster/internal/stage"
)

// ManualResolvConf is the resolver file the kubelet of a manual machine hands to
// its pods (--resolv-conf), in place of the machine's own.
const ManualResolvConf = "/etc/kluster/resolv.conf"

// cloudInitDisabled is the file that keeps cloud-init off at every boot
// while it exists (cloud-init's systemd generator reads it).
const cloudInitDisabled = "/etc/cloud/cloud-init.disabled"

// klusterMark is the first words of every file kluster writes, so a leave
// removes only kluster's own: an operator's cloud-init.disabled stays.
const klusterMark = "# Written by kluster"

const cloudInitOff = klusterMark + ` (` + manualRunbook + `).
# cloud-init stays off while this machine is a Node. At each boot it would
# write /etc/hosts again without the Control Plane endpoint, and a changed
# setting would make the machine a new instance with new SSH host keys.
# kluster node remove deletes this file.
`

// ManualNodeSettings takes over two things a manual machine's installer manages,
// so that they no longer depend on its site (ADR 0016):
//
//   - The pods' resolvers. A machine's own resolver can carry what its LAN
//     announces: a router's search domains and link-local server, which
//     systemd-networkd takes from IPv6 router advertisements. The kubelet
//     instead reads kluster's own file, with public resolvers and no search
//     domain; the machine itself keeps its resolver.
//   - The Control Plane endpoint in /etc/hosts across a boot. cloud-init with
//     manage_etc_hosts (as Proxmox sets it) writes the file again at each
//     boot and drops the line kube-prep added, and the kubelet cannot
//     register. cloud-init is turned off for good once the machine is built;
//     its network configuration stays on disk and still applies.
//
// manual-leave undoes both.
type ManualNodeSettings struct {
	// Nameservers are the pods' resolvers, as IP addresses.
	Nameservers []string
	// root prefixes every path: empty on a machine, a directory in tests.
	root string
}

func (ManualNodeSettings) Name() string    { return "manual-node-settings" }
func (ManualNodeSettings) Runbook() string { return manualRunbook }

// ResolvConf is the file the pods' resolver configuration starts from.
func (s ManualNodeSettings) ResolvConf() string {
	var b strings.Builder
	b.WriteString(klusterMark + " (" + manualRunbook + ").\n")
	b.WriteString("# The kubelet hands these resolvers to the pods (--resolv-conf).\n")
	for _, ns := range s.Nameservers {
		b.WriteString("nameserver " + ns + "\n")
	}
	return b.String()
}

func (s ManualNodeSettings) script() string {
	resolv, off := s.root+ManualResolvConf, s.root+cloudInitDisabled
	return `mkdir -p ` + s.root + `/etc/kluster ` + s.root + `/etc/cloud
` + heredoc(resolv, s.ResolvConf()) + `if [ ! -e ` + off + ` ] || grep -qF '` + klusterMark + `' ` + off + `; then
` + heredoc(off, cloudInitOff) + `fi
`
}

func (s ManualNodeSettings) checks() []check {
	sum := sha256.Sum256([]byte(s.ResolvConf()))
	return []check{
		{"resolv-conf", `[ "$(sha256sum < ` + s.root + ManualResolvConf + ` | cut -d' ' -f1)" = ` + hex.EncodeToString(sum[:]) + " ]"},
		{"cloud-init-off", "[ -e " + s.root + cloudInitDisabled + " ]"},
	}
}

func (s ManualNodeSettings) Probe(ctx context.Context, h *stage.Host) (stage.Status, error) {
	return probe(ctx, h, s.checks())
}

func (s ManualNodeSettings) Preview(context.Context, *stage.Host) (string, error) {
	return s.script(), nil
}

func (s ManualNodeSettings) Act(ctx context.Context, h *stage.Host) error {
	if len(s.Nameservers) == 0 {
		return errors.New("manual-node-settings: no nameservers for the pods")
	}
	_, err := runScript(ctx, h, s.Name(), s.script())
	return err
}

// manualSettingsLeave is the part of manual-leave that undoes manual-node-settings.
func manualSettingsLeave() string {
	return `rm -f ` + ManualResolvConf + `
if grep -qsF '` + klusterMark + `' ` + cloudInitDisabled + `; then rm -f ` + cloudInitDisabled + `; fi
`
}
