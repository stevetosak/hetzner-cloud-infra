package coreset

import (
	"errors"
	"fmt"
	"io/fs"
	"path"
	"slices"
	"strings"
)

// The files of the Clients (ADR 0015, Amendment 2026-12-11).
const (
	// ClientsAppSetFile holds the clients ApplicationSet. Its list is the
	// admission decision: a Client is named everywhere else because it is
	// listed there.
	ClientsAppSetFile = "core/argocd/clients-applicationset.yaml"
	// ClientsDir holds clients/<name>/: the Client's namespace file and the
	// ciphertext of its Secrets, what the seed and kluster secrets apply.
	ClientsDir = "clients"
	// ClientComponent is the component of core/limit-ranges that a Client's
	// directory takes: the CPU limit and the ResourceQuota.
	ClientComponent = "../client"

	clientsAppSet = "clients"

	// podSecurityEnforce is the Pod Security label a Client's namespace
	// carries with the value podSecurityRestricted.
	podSecurityEnforce    = "pod-security.kubernetes.io/enforce"
	podSecurityRestricted = "restricted"
)

// GroupKind is one kind of an AppProject's resource whitelist.
type GroupKind struct {
	Group string `yaml:"group"`
	Kind  string `yaml:"kind"`
}

// ClientKinds are the kinds a Client's overlay may hold. Its AppProject
// admits these and no other; the platform makes everything else.
var ClientKinds = []GroupKind{
	{Group: "apps", Kind: "Deployment"},
	{Group: "", Kind: "Service"},
	{Group: "", Kind: "ConfigMap"},
	{Group: "gateway.networking.k8s.io", Kind: "HTTPRoute"},
}

// Client is one element of the clients ApplicationSet's list: the
// Application Name, in the AppProject and the namespace of the same name,
// syncs Path of the Client's repository RepoURL.
type Client struct {
	Name    string `yaml:"name"`
	RepoURL string `yaml:"repoURL"`
	Path    string `yaml:"path"`
}

// Clients returns the Clients the clients ApplicationSet lists, in order.
// A tree without the ApplicationSet's file has no Clients: the seed reads
// the synced revision too, and master before the first Client lacks it.
func Clients(fsys fs.FS) ([]Client, error) {
	if _, err := fs.Stat(fsys, ClientsAppSetFile); errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	o, err := find(fsys, ClientsAppSetFile, "ApplicationSet", clientsAppSet)
	if err != nil {
		return nil, err
	}
	var as struct {
		Spec struct {
			Generators []struct {
				List *struct {
					Elements []Client `yaml:"elements"`
				} `yaml:"list"`
			} `yaml:"generators"`
		} `yaml:"spec"`
	}
	if err := o.Node.Decode(&as); err != nil {
		return nil, fmt.Errorf("%s: %w", ClientsAppSetFile, err)
	}
	if len(as.Spec.Generators) != 1 || as.Spec.Generators[0].List == nil {
		return nil, fmt.Errorf("%s: want exactly one list generator", ClientsAppSetFile)
	}
	els := as.Spec.Generators[0].List.Elements
	seen := map[string]bool{}
	for _, c := range els {
		switch {
		case !dnsLabel.MatchString(c.Name):
			return nil, fmt.Errorf("%s: client name %q is not a namespace name", ClientsAppSetFile, c.Name)
		case seen[c.Name]:
			return nil, fmt.Errorf("%s: client %s is listed twice", ClientsAppSetFile, c.Name)
		case !strings.HasPrefix(c.RepoURL, "https://") || !strings.HasSuffix(c.RepoURL, ".git"):
			return nil, fmt.Errorf("%s: client %s: repoURL %q is not https://….git", ClientsAppSetFile, c.Name, c.RepoURL)
		case c.Path == "" || path.IsAbs(c.Path) || path.Clean(c.Path) != c.Path || strings.HasPrefix(c.Path, ".."):
			return nil, fmt.Errorf("%s: client %s: path %q is not a clean relative path", ClientsAppSetFile, c.Name, c.Path)
		}
		seen[c.Name] = true
	}
	return els, nil
}

// ClientNamespaceFile is the namespace file of a Client.
func ClientNamespaceFile(name string) string {
	return ClientsDir + "/" + name + "/namespace.yaml"
}

// checkClients treats the clients list as the source of truth: each Client
// needs the platform side in every other place, and nothing wider.
func checkClients(fsys fs.FS, coreDests []string) []error {
	clients, err := Clients(fsys)
	if err != nil {
		return []error{err}
	}
	projects, err := Projects(fsys)
	if err != nil {
		return []error{err}
	}
	listeners, err := gatewayListeners(fsys)
	if err != nil {
		return []error{err}
	}
	apps, err := appNames(fsys)
	if err != nil {
		return []error{err}
	}
	reloader, err := reloaderScope(fsys)
	if err != nil {
		return []error{err}
	}
	limitRanges, err := kustomizationResources(fsys, LimitRangesDir)
	if err != nil {
		return []error{err}
	}

	var errs []error
	for _, c := range clients {
		if slices.Contains(projects, c.Name) {
			errs = append(errs, fmt.Errorf("%s: %s is a Client and a project; a name is one or the other", ClientsAppSetFile, c.Name))
		}
		errs = append(errs, checkClientAppProject(fsys, c)...)
		errs = append(errs, checkClientNamespace(fsys, c.Name)...)
		errs = append(errs, checkLimitRange(fsys, c.Name, limitRanges, coreDests)...)
		errs = append(errs, checkClientLimitRange(fsys, c.Name)...)
		errs = append(errs, checkClientListeners(listeners, c.Name)...)
		// The platform makes the Client's Secret, so Reloader must see it.
		errs = append(errs, reloader.covers(c.Name)...)
		if apps[c.Name] {
			errs = append(errs, fmt.Errorf("%s: names the Client %s; the deploy catalog is public, a Client stays out of it", AppsFile, c.Name))
		}
	}
	return errs
}

// checkClientAppProject refuses a Client's AppProject that reaches beyond
// the Client's repository, its namespace or the Client kinds.
func checkClientAppProject(fsys fs.FS, c Client) []error {
	o, err := find(fsys, AppProjectsFile, "AppProject", c.Name)
	if err != nil {
		return []error{err}
	}
	var p struct {
		Spec struct {
			SourceRepos  []string `yaml:"sourceRepos"`
			Destinations []struct {
				Namespace string `yaml:"namespace"`
			} `yaml:"destinations"`
			ClusterResourceWhitelist   []GroupKind `yaml:"clusterResourceWhitelist"`
			NamespaceResourceWhitelist []GroupKind `yaml:"namespaceResourceWhitelist"`
		} `yaml:"spec"`
	}
	if err := o.Node.Decode(&p); err != nil {
		return []error{fmt.Errorf("%s: %w", AppProjectsFile, err)}
	}
	var errs []error
	where := fmt.Sprintf("%s: AppProject %s", AppProjectsFile, c.Name)
	if !slices.Equal(p.Spec.SourceRepos, []string{c.RepoURL}) {
		errs = append(errs, fmt.Errorf("%s has sourceRepos %v; want only %s", where, p.Spec.SourceRepos, c.RepoURL))
	}
	var dests []string
	for _, d := range p.Spec.Destinations {
		dests = append(dests, d.Namespace)
	}
	if !slices.Equal(dests, []string{c.Name}) {
		errs = append(errs, fmt.Errorf("%s has destinations %v; want only %s", where, dests, c.Name))
	}
	if len(p.Spec.ClusterResourceWhitelist) > 0 {
		errs = append(errs, fmt.Errorf("%s admits cluster-scoped kinds; a Client gets none", where))
	}
	if len(p.Spec.NamespaceResourceWhitelist) == 0 {
		errs = append(errs, fmt.Errorf("%s has no namespaceResourceWhitelist, which admits every kind; list the Client kinds", where))
	}
	for _, k := range p.Spec.NamespaceResourceWhitelist {
		if !slices.Contains(ClientKinds, k) {
			errs = append(errs, fmt.Errorf("%s admits %s/%s; a Client's overlay holds only %v", where, k.Group, k.Kind, ClientKinds))
		}
	}
	return errs
}

// checkClientNamespace refuses a Client without its namespace file, or one
// whose namespace does not enforce Pod Security restricted.
func checkClientNamespace(fsys fs.FS, name string) []error {
	file := ClientNamespaceFile(name)
	o, err := find(fsys, file, "Namespace", name)
	if err != nil {
		return []error{err}
	}
	var ns struct {
		Metadata struct {
			Labels map[string]string `yaml:"labels"`
		} `yaml:"metadata"`
	}
	if err := o.Node.Decode(&ns); err != nil {
		return []error{fmt.Errorf("%s: %w", file, err)}
	}
	if ns.Metadata.Labels[podSecurityEnforce] != podSecurityRestricted {
		return []error{fmt.Errorf("%s: Namespace %s does not carry %s: %s", file, name, podSecurityEnforce, podSecurityRestricted)}
	}
	return nil
}

// checkClientLimitRange refuses a Client's LimitRange directory without the
// client component, which carries the CPU limit and the ResourceQuota.
func checkClientLimitRange(fsys fs.FS, name string) []error {
	dir := LimitRangesDir + "/" + name
	k, err := readKustomization(fsys, dir)
	if err != nil {
		return nil // checkLimitRange names it
	}
	if !slices.Contains(k.Components, ClientComponent) {
		return []error{fmt.Errorf("%s/kustomization.yaml: does not take the component %s; a Client's namespace gets the CPU limit and the ResourceQuota", dir, ClientComponent)}
	}
	return nil
}

// checkClientListeners refuses a Client on a shared listener, a listener
// that admits the Client beside another namespace or without a hostname,
// and a Client no listener admits.
func checkClientListeners(listeners []listener, name string) []error {
	var errs []error
	own := 0
	for _, l := range listeners {
		if !slices.Contains(l.Namespaces, name) {
			continue
		}
		switch {
		case l.Hostname == "":
			errs = append(errs, fmt.Errorf("%s: listener %s has no hostname and admits the Client %s; a Client's hosts get listeners of their own", GatewayFile, l.Name, name))
		case len(l.Namespaces) != 1:
			errs = append(errs, fmt.Errorf("%s: listener %s admits %v; a Client's listener admits %s alone", GatewayFile, l.Name, l.Namespaces, name))
		default:
			own++
		}
	}
	if own == 0 && len(errs) == 0 {
		errs = append(errs, fmt.Errorf("%s: no listener admits the Client %s; give each of its hosts a listener with that hostname", GatewayFile, name))
	}
	return errs
}

// clientHosts returns, for each hostname of a Client's listener, the file
// that names it. A Client's routes are in its own repository; the listener's
// hostname is the host the platform serves for it.
func clientHosts(fsys fs.FS) (map[string]string, error) {
	clients, err := Clients(fsys)
	if err != nil {
		return nil, err
	}
	listeners, err := gatewayListeners(fsys)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, l := range listeners {
		if l.Hostname == "" || len(l.Namespaces) != 1 {
			continue
		}
		if slices.ContainsFunc(clients, func(c Client) bool { return c.Name == l.Namespaces[0] }) {
			out[l.Hostname] = GatewayFile
		}
	}
	return out, nil
}
