package seed

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"slices"
	"strings"

	"github.com/stevetosak/hetzner-cloud-infra/tools/kluster/internal/coreset"
	"github.com/stevetosak/hetzner-cloud-infra/tools/kluster/internal/local"
	"github.com/stevetosak/hetzner-cloud-infra/tools/kluster/internal/stage"
)

// LiveLink is one way a rehearsal could act on the live outside world, and
// the read of the running cluster that shows its cut holds.
type LiveLink struct {
	What string
	// Get is the object kubectl reads: kind, namespace ("" when
	// cluster-scoped) and name. -o name only for a Secret.
	Kind, Namespace, Name string
	// AnyOfKind reads every object of the kind in the namespace, as one JSON
	// List, in place of one Name. A link sets either Name or AnyOfKind.
	AnyOfKind bool
	// Holds reports whether the cut holds, given the object's JSON (or its
	// name, for a Secret); found is false when there is no such object.
	Holds func(obj []byte, found bool, c *Cuts) (bool, error)
}

// Cut is the rehearsal cut of one core directory (core/rehearsal/<Dir>) and
// the live links it removes. A cut that removes none says why it exists.
type Cut struct {
	Dir   string
	Links []LiveLink
	Why   string
}

// RehearsalCuts lists every rehearsal cut. A test fails when a directory in
// core/rehearsal has no entry here (ADR 0009, Amendment 2026-10-25).
var RehearsalCuts = []Cut{
	{Dir: "argocd", Links: []LiveLink{
		{What: "a deploy notification (Telegram, the deploy catalog): the notifications controller runs",
			Kind: "deployments.apps", Namespace: "argocd", Name: "argocd-notifications-controller", Holds: zeroReplicas},
		{What: "a deploy notification: the notifications Secret exists",
			Kind: "secrets", Namespace: "argocd", Name: "argocd-notifications-secret", Holds: absent},
		{What: "an app deploy beyond the rehearsed projects: the projects ApplicationSet syncs another overlay or revision",
			Kind: "applicationsets.argoproj.io", Namespace: "argocd", Name: "projects", Holds: rehearsedProjectsOnly},
		{What: "a sync from a Client's private repository with the live credential: the clients ApplicationSet exists",
			Kind: "applicationsets.argoproj.io", Namespace: "argocd", Name: "clients", Holds: absent},
	}},
	{Dir: "cert-manager", Links: []LiveLink{
		{What: "a real certificate: ClusterIssuer letsencrypt-prod asks Let's Encrypt (rate limits shared with live)",
			Kind: "clusterissuers.cert-manager.io", Name: "letsencrypt-prod", Holds: noACME},
		{What: "a DNS write: the live Cloudflare token is in the cluster",
			Kind: "secrets", Namespace: "cert-manager", Name: "cloudflare-dns-token", Holds: absent},
	}},
	{Dir: "cnpg", Links: []LiveLink{
		{What: "a write to the live backups: ObjectStore tosak-pg-backups does not archive to the rehearsal bucket",
			Kind: "objectstores.barmancloud.cnpg.io", Namespace: "pg-cluster", Name: "tosak-pg-backups", Holds: rehearsalBucket},
	}},
	{Dir: "monitoring", Links: []LiveLink{
		{What: "an alert to Telegram or a ping of the live Watchdog check: the Secret monitoring/alertmanager-receivers exists",
			Kind: "secrets", Namespace: "monitoring", Name: "alertmanager-receivers", Holds: absent},
		{What: "an alert to Telegram or a ping of the live Watchdog check: Alertmanager mounts alertmanager-receivers",
			Kind: "alertmanagers.monitoring.coreos.com", Namespace: "monitoring", Name: "kps-alertmanager", Holds: noReceiversMount},
		{What: "a probe of the live hosts: a Probe in monitoring targets something other than a private address or a cluster name",
			Kind: "probes.monitoring.coreos.com", Namespace: "monitoring", AnyOfKind: true, Holds: insideTargetsOnly},
	}},
	{Dir: "nodes", Links: []LiveLink{
		{What: "a write to the public branch mesh-catalog: CronJob nodes/mesh-catalog exists",
			Kind: "cronjobs.batch", Namespace: "nodes", Name: "mesh-catalog", Holds: absent},
		{What: "a write to the public branch mesh-catalog: the Secret nodes/mesh-catalog-github exists",
			Kind: "secrets", Namespace: "nodes", Name: "mesh-catalog-github", Holds: absent},
	}},
	{Dir: "pg-drill", Links: []LiveLink{
		{What: "a restore of the live backups: ObjectStore pg-drill/tosak-pg-backups-readonly does not read the rehearsal bucket",
			Kind: "objectstores.barmancloud.cnpg.io", Namespace: "pg-drill", Name: "tosak-pg-backups-readonly", Holds: rehearsalBucket},
		{What: "a drill report to Telegram: the Secret pg-drill/telegram exists",
			Kind: "secrets", Namespace: "pg-drill", Name: "telegram", Holds: absent},
		{What: "a drill result the live watcher reads: the Secret pg-drill/r2-drill-results-credentials exists",
			Kind: "secrets", Namespace: "pg-drill", Name: "r2-drill-results-credentials", Holds: absent},
		{What: "a drill on its own schedule or with a live report: CronJob restore-drill is not suspended or its REPORT is not log",
			Kind: "cronjobs.batch", Namespace: "pg-drill", Name: "restore-drill", Holds: suspendedLogOnlyDrill},
	}},
	{Dir: "reloader", Why: "drops Reloader's Roles in the namespaces of the projects a rehearsal does not run; no live link"},
}

// Cuts is done when no live link remains in the running cluster. It only
// reads; while a link remains the rehearsal stops (a rehearsal only).
type Cuts struct {
	// Bucket is the rehearsal archive bucket.
	Bucket string
	// Revision is the git revision a rehearsal syncs (the branch rehearsal).
	Revision string

	broken []string
}

func (*Cuts) Name() string    { return "rehearsal-cuts" }
func (*Cuts) Runbook() string { return Runbook + "#rehearsal-cuts" }

func (c *Cuts) Probe(ctx context.Context, h *stage.Host) (stage.Status, error) {
	c.broken = nil
	n := 0
	for _, cut := range RehearsalCuts {
		for _, l := range cut.Links {
			n++
			obj, found, err := get(ctx, h, l)
			if err != nil {
				return stage.Status{}, err
			}
			ok, err := l.Holds(obj, found, c)
			if err != nil {
				return stage.Status{}, fmt.Errorf("%s: %w", l.What, err)
			}
			if !ok {
				c.broken = append(c.broken, "core/rehearsal/"+cut.Dir+": "+l.What)
			}
		}
	}
	if len(c.broken) == 0 {
		return stage.Status{Done: true, Detail: fmt.Sprintf("no live link: %d cut(s) hold", n)}, nil
	}
	return stage.Status{Detail: fmt.Sprintf("%d live link(s) remain", len(c.broken))}, nil
}

func (c *Cuts) Preview(context.Context, *stage.Host) (string, error) {
	if len(c.broken) == 0 {
		return "read only: show from the cluster that each rehearsal cut holds\n", nil
	}
	return "live links:\n  " + strings.Join(c.broken, "\n  ") + "\n", nil
}

func (c *Cuts) Act(context.Context, *stage.Host) error {
	return fmt.Errorf("the rehearsal can act on something live (the links above): it stops here; kluster down clears it away")
}

// get reads one object; found is false when it does not exist.
func get(ctx context.Context, h *stage.Host, l LiveLink) ([]byte, bool, error) {
	if err := l.validate(); err != nil {
		return nil, false, err
	}
	args := []string{"get", l.Kind}
	if !l.AnyOfKind {
		args = append(args, l.Name)
	}
	args = append(args, "--ignore-not-found")
	if l.Namespace != "" {
		args = append(args, "-n", l.Namespace)
	}
	// A Secret is read by name only: it holds values.
	if l.Kind == "secrets" {
		args = append(args, "-o", "name")
	} else {
		args = append(args, "-o", "json")
	}
	q := make([]string, len(args))
	for i, a := range args {
		q[i] = local.Quote(a)
	}
	out, err := h.Exec.Run(ctx, adminEnv+"kubectl "+strings.Join(q, " "))
	if err != nil {
		return nil, false, err
	}
	out = strings.TrimSpace(out)
	return []byte(out), out != "", nil
}

// validate refuses a link that names both one object and the whole kind,
// or neither.
func (l LiveLink) validate() error {
	if l.AnyOfKind == (l.Name != "") {
		return fmt.Errorf("live link %q: set either Name or AnyOfKind", l.What)
	}
	return nil
}

func absent(_ []byte, found bool, _ *Cuts) (bool, error) { return !found, nil }

func zeroReplicas(obj []byte, found bool, _ *Cuts) (bool, error) {
	if !found {
		return true, nil
	}
	var d struct {
		Spec struct {
			Replicas *int `json:"replicas"`
		} `json:"spec"`
	}
	if err := json.Unmarshal(obj, &d); err != nil {
		return false, err
	}
	return d.Spec.Replicas != nil && *d.Spec.Replicas == 0, nil
}

func noACME(obj []byte, found bool, _ *Cuts) (bool, error) {
	if !found {
		return true, nil
	}
	var i struct {
		Spec map[string]json.RawMessage `json:"spec"`
	}
	if err := json.Unmarshal(obj, &i); err != nil {
		return false, err
	}
	_, acme := i.Spec["acme"]
	return !acme, nil
}

// noReceiversMount holds when the Alertmanager mounts no Secret
// alertmanager-receivers, whose files the live config sends with.
func noReceiversMount(obj []byte, found bool, _ *Cuts) (bool, error) {
	if !found {
		return true, nil
	}
	var a struct {
		Spec struct {
			Secrets []string `json:"secrets"`
		} `json:"spec"`
	}
	if err := json.Unmarshal(obj, &a); err != nil {
		return false, err
	}
	return !slices.Contains(a.Spec.Secrets, "alertmanager-receivers"), nil
}

func rehearsalBucket(obj []byte, found bool, c *Cuts) (bool, error) {
	if !found {
		return true, nil
	}
	var s struct {
		Spec struct {
			Configuration struct {
				DestinationPath string `json:"destinationPath"`
			} `json:"configuration"`
		} `json:"spec"`
	}
	if err := json.Unmarshal(obj, &s); err != nil {
		return false, err
	}
	return c.Bucket != "" && s.Spec.Configuration.DestinationPath == "s3://"+c.Bucket+"/", nil
}

// rehearsedProjectsOnly holds when the projects ApplicationSet syncs only
// rehearsal overlays, from the rehearsal's revision (core/rehearsal/argocd).
func rehearsedProjectsOnly(obj []byte, found bool, c *Cuts) (bool, error) {
	if !found {
		return true, nil
	}
	var a struct {
		Spec struct {
			Generators []struct {
				Git *struct {
					Revision    string `json:"revision"`
					Directories []struct {
						Path    string `json:"path"`
						Exclude bool   `json:"exclude"`
					} `json:"directories"`
				} `json:"git"`
			} `json:"generators"`
			Template struct {
				Spec struct {
					Source struct {
						TargetRevision string `json:"targetRevision"`
					} `json:"source"`
				} `json:"spec"`
			} `json:"template"`
		} `json:"spec"`
	}
	if err := json.Unmarshal(obj, &a); err != nil {
		return false, err
	}
	if c.Revision == "" || a.Spec.Template.Spec.Source.TargetRevision != c.Revision {
		return false, nil
	}
	for _, g := range a.Spec.Generators {
		if g.Git == nil || g.Git.Revision != c.Revision {
			return false, nil
		}
		for _, d := range g.Git.Directories {
			if !d.Exclude && !strings.HasSuffix(d.Path, "/"+coreset.RehearsalOverlaySuffix) {
				return false, nil
			}
		}
	}
	return true, nil
}

// insideTargetsOnly holds when every Probe in the List targets a private
// address or a cluster name, so no probe leaves for the live outside world.
// A Probe that discovers its targets (ingress) does not hold.
func insideTargetsOnly(obj []byte, found bool, _ *Cuts) (bool, error) {
	if !found {
		return true, nil
	}
	var l struct {
		Items []struct {
			Spec struct {
				Targets struct {
					StaticConfig *struct {
						Static []string `json:"static"`
					} `json:"staticConfig"`
					Ingress json.RawMessage `json:"ingress"`
				} `json:"targets"`
			} `json:"spec"`
		} `json:"items"`
	}
	if err := json.Unmarshal(obj, &l); err != nil {
		return false, err
	}
	for _, p := range l.Items {
		if len(p.Spec.Targets.Ingress) > 0 {
			return false, nil
		}
		if p.Spec.Targets.StaticConfig == nil {
			continue
		}
		for _, t := range p.Spec.Targets.StaticConfig.Static {
			if !insideTarget(t) {
				return false, nil
			}
		}
	}
	return true, nil
}

// insideTarget reports whether a probe target (host:port or a URL) is a
// private or loopback address or a name inside the cluster.
func insideTarget(target string) bool {
	host := target
	if strings.Contains(target, "://") {
		u, err := url.Parse(target)
		if err != nil {
			return false
		}
		host = u.Hostname()
	} else if h, _, err := net.SplitHostPort(target); err == nil {
		host = h
	}
	if a, err := netip.ParseAddr(host); err == nil {
		return a.IsPrivate() || a.IsLoopback()
	}
	return strings.HasSuffix(host, ".svc") || strings.HasSuffix(host, ".svc.cluster.local")
}

// suspendedLogOnlyDrill holds when the CronJob is suspended and its drill
// container reports with REPORT=log only (core/rehearsal/pg-drill).
func suspendedLogOnlyDrill(obj []byte, found bool, _ *Cuts) (bool, error) {
	if !found {
		return true, nil
	}
	var cj struct {
		Spec struct {
			Suspend     *bool `json:"suspend"`
			JobTemplate struct {
				Spec struct {
					Template struct {
						Spec struct {
							Containers []struct {
								Env []struct {
									Name  string `json:"name"`
									Value string `json:"value"`
								} `json:"env"`
							} `json:"containers"`
						} `json:"spec"`
					} `json:"template"`
				} `json:"spec"`
			} `json:"jobTemplate"`
		} `json:"spec"`
	}
	if err := json.Unmarshal(obj, &cj); err != nil {
		return false, err
	}
	if cj.Spec.Suspend == nil || !*cj.Spec.Suspend {
		return false, nil
	}
	cs := cj.Spec.JobTemplate.Spec.Template.Spec.Containers
	if len(cs) == 0 {
		return false, nil
	}
	for _, c := range cs {
		logOnly := false
		for _, e := range c.Env {
			if e.Name == "REPORT" {
				logOnly = e.Value == "log"
			}
		}
		if !logOnly {
			return false, nil
		}
	}
	return true, nil
}
