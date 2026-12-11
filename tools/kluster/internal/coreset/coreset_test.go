package coreset

import (
	"io/fs"
	"os"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/stevetosak/hetzner-cloud-infra/tools/kluster/internal/catalog"
)

// repoRoot is the top of the repository, from this package's directory.
const repoRoot = "../../../.."

// repoFS copies the files the check reads out of the real repository, so a
// test can break one of them and leave the rest as they are on the branch.
func repoFS(t *testing.T) fstest.MapFS {
	t.Helper()
	src := os.DirFS(repoRoot)
	m := fstest.MapFS{}
	for _, top := range []string{"core", "projects", ClientsDir} {
		err := fs.WalkDir(src, top, func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !(strings.HasSuffix(p, ".yaml") || strings.HasSuffix(p, ".json")) {
				return err
			}
			data, err := fs.ReadFile(src, p)
			m[p] = &fstest.MapFile{Data: data}
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, f := range []string{AppsFile, catalog.FileName} {
		data, err := fs.ReadFile(src, f)
		if err != nil {
			t.Fatal(err)
		}
		m[f] = &fstest.MapFile{Data: data}
	}
	return m
}

func edit(t *testing.T, m fstest.MapFS, file, old, new string) {
	t.Helper()
	f, ok := m[file]
	if !ok {
		t.Fatalf("%s is not in the repository", file)
	}
	s := string(f.Data)
	if strings.Count(s, old) != 1 {
		t.Fatalf("%s: %q occurs %d times, want once", file, old, strings.Count(s, old))
	}
	m[file] = &fstest.MapFile{Data: []byte(strings.Replace(s, old, new, 1))}
}

func TestTheRepositoryPasses(t *testing.T) {
	if errs := Check(os.DirFS(repoRoot)); len(errs) > 0 {
		t.Fatalf("the branch fails its own check: %v", errs)
	}
}

func TestListsAreRead(t *testing.T) {
	fsys := os.DirFS(repoRoot)
	core, err := Core(fsys)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(core, func(e Element) bool {
		return e == Element{Dir: "cnpg", Path: "core/cnpg", Namespace: "cnpg-system"}
	}) {
		t.Errorf("core list lacks cnpg: %+v", core)
	}
	reh, err := Rehearsal(fsys)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(reh, Element{Dir: "pg-drill", Path: "core/rehearsal/pg-drill", Namespace: "pg-drill"}) {
		t.Errorf("the rehearsal list must run the Restore Drill from its cut: %+v", reh)
	}
	if rp, err := RehearsalProjects(fsys); err != nil || !slices.Equal(rp, []string{"mail"}) {
		t.Errorf("RehearsalProjects = %v, %v; want [mail]", rp, err)
	}
	for rehearsal, want := range map[bool]string{false: "HEAD", true: "rehearsal"} {
		if rev, err := TargetRevision(fsys, rehearsal); err != nil || rev != want {
			t.Errorf("TargetRevision(rehearsal %t) = %q, %v; want %q", rehearsal, rev, err, want)
		}
	}
	projects, err := Projects(fsys)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(projects, []string{"authos", "doma", "tosak-net", "mail"}) {
		t.Errorf("projects = %v", projects)
	}
}

// The seed reads the synced revision with SeedFor too; a revision from
// before the first Client has no clients ApplicationSet and must seed.
func TestARevisionWithoutClientsSeeds(t *testing.T) {
	m := repoFS(t)
	delete(m, ClientsAppSetFile)
	s, err := SeedFor(m, false)
	if err != nil {
		t.Fatalf("SeedFor without %s: %v", ClientsAppSetFile, err)
	}
	if len(s.Clients) != 0 {
		t.Errorf("Clients = %v; want none", s.Clients)
	}
}

// Each case breaks the repository in one place and names the refusal it
// must cause, so a rule that stops firing fails here.
func TestEachRuleFires(t *testing.T) {
	cases := []struct {
		name string
		mut  func(t *testing.T, m fstest.MapFS)
		want string
	}{
		{"a Secret in a build", func(t *testing.T, m fstest.MapFS) {
			edit(t, m, "core/argocd/kustomization.yaml", "  - httproute.yaml\n", "  - httproute.yaml\n  - argocd-notifications-secret.enc.yaml\n")
		}, "a Secret: kluster secrets apply owns it"},
		{"the database Cluster in a build", func(t *testing.T, m fstest.MapFS) {
			edit(t, m, "core/cnpg/kustomization.yaml", "  - objectstore.yaml\n", "  - objectstore.yaml\n  - pg-cluster.yaml\n")
		}, "kluster db create owns it"},
		{"the Cluster's directory in a build", func(t *testing.T, m fstest.MapFS) {
			edit(t, m, "core/cnpg/kustomization.yaml", "  - objectstore.yaml\n", "  - objectstore.yaml\n  - cluster/fresh\n")
		}, "kluster db create owns it"},
		{"a recovery overlay behind the Cluster", func(t *testing.T, m fstest.MapFS) {
			edit(t, m, "core/cnpg/cluster/fresh/pg-cluster.yaml", "serverName: tosak-pg-cluster-g1\n", "serverName: tosak-pg-cluster-g2\n")
		}, "tests serverName"},
		{"CRDs in a build", func(t *testing.T, m fstest.MapFS) {
			edit(t, m, "core/gateway/kustomization.yaml", "  - gateway.yaml\n", "  - gateway.yaml\n  - crds.yaml\n")
		}, "CRDs: the seed owns them"},
		{"a namespace file in a build", func(t *testing.T, m fstest.MapFS) {
			edit(t, m, "core/redis/kustomization.yaml", "  - service.yaml\n", "  - service.yaml\n  - namespace.yaml\n")
		}, "Namespaces: the seed owns them"},
		{"a values file in a build", func(t *testing.T, m fstest.MapFS) {
			edit(t, m, "core/cert-manager/kustomization.yaml", "  - clusterissuer.yaml\n", "  - clusterissuer.yaml\n  - cert-manager-values.yaml\n")
		}, "Helm values"},
		{"a Namespace under another name", func(t *testing.T, m fstest.MapFS) {
			m["core/redis/service.yaml"] = &fstest.MapFile{Data: append(m["core/redis/service.yaml"].Data,
				[]byte("\n---\napiVersion: v1\nkind: Namespace\nmetadata:\n  name: sneaky\n")...)}
		}, "holds Namespace sneaky"},
		{"a missing resource", func(t *testing.T, m fstest.MapFS) {
			delete(m, "core/redis/service.yaml")
		}, "service.yaml, which does not exist"},
		{"a remote resource", func(t *testing.T, m fstest.MapFS) {
			edit(t, m, "core/redis/kustomization.yaml", "  - service.yaml\n", "  - service.yaml\n  - https://example.com/x.yaml\n")
		}, "remote resource"},
		{"an unsynced core kustomization", func(t *testing.T, m fstest.MapFS) {
			m["core/unlisted/kustomization.yaml"] = &fstest.MapFile{Data: []byte("resources: []\n")}
		}, "core/unlisted/kustomization.yaml: no Application syncs it"},
		{"a route without a probe", func(t *testing.T, m fstest.MapFS) {
			edit(t, m, "core/monitoring/probes/public-hosts.yaml", "        - https://doma.tosak.net/api/health/live\n", "")
		}, "projects/doma/httproute.yaml: host doma.tosak.net has no probe"},
		{"a probe without a route", func(t *testing.T, m fstest.MapFS) {
			edit(t, m, "core/monitoring/probes/public-hosts.yaml", "        - https://www.tosak.net/\n", "        - https://www.tosak.net/\n        - https://imaps.tosak.net/\n")
		}, "a probe targets imaps.tosak.net, which no synced HTTPRoute serves"},
		{"a route whose probe is in another job", func(t *testing.T, m fstest.MapFS) {
			edit(t, m, "core/monitoring/probes/public-hosts.yaml", "        - https://doma.tosak.net/api/health/live\n", "")
			m["core/monitoring/probes/public-hosts.yaml"] = &fstest.MapFile{Data: append(m["core/monitoring/probes/public-hosts.yaml"].Data,
				[]byte("---\napiVersion: monitoring.coreos.com/v1\nkind: Probe\nmetadata:\n  name: other\n  namespace: monitoring\n"+
					"spec:\n  jobName: other\n  targets:\n    staticConfig:\n      static:\n        - https://doma.tosak.net/\n")...)}
		}, "projects/doma/httproute.yaml: host doma.tosak.net has no probe"},
		{"a probe that is not an https URL", func(t *testing.T, m fstest.MapFS) {
			edit(t, m, "core/monitoring/probes/public-hosts.yaml", "        - https://www.tosak.net/\n", "        - www.tosak.net\n")
		}, `target "www.tosak.net" is not an https URL`},
		{"a probe that discovers its targets", func(t *testing.T, m fstest.MapFS) {
			edit(t, m, "core/monitoring/probes/public-hosts.yaml", "    staticConfig:\n      static:\n        - https://www.tosak.net/\n",
				"    ingress:\n      selector: {}\n")
		}, "list the targets in staticConfig.static"},
		{"a core namespace outside the AppProject", func(t *testing.T, m fstest.MapFS) {
			edit(t, m, AppProjectsFile, "    - {server: https://kubernetes.default.svc, namespace: cnpg-system}\n", "")
		}, "namespace cnpg-system of cnpg is not a destination"},
		{"a rehearsal element not in the main list", func(t *testing.T, m fstest.MapFS) {
			edit(t, m, RehearsalArgoCDFile, "          - {dir: redis, path: core/redis, namespace: redis}\n",
				"          - {dir: redis, path: core/redis, namespace: redis}\n          - {dir: extra, path: core/extra, namespace: extra}\n")
		}, "dir extra is not in the main list"},
		{"a rehearsal element pointing elsewhere", func(t *testing.T, m fstest.MapFS) {
			edit(t, m, RehearsalArgoCDFile, "path: core/rehearsal/cert-manager,", "path: core/gateway,")
		}, "dir cert-manager syncs core/gateway"},
		{"a project without an AppProject", func(t *testing.T, m fstest.MapFS) {
			edit(t, m, AppProjectsFile, "  name: doma\n", "  name: doma-old\n")
		}, `no AppProject "doma"`},
		{"a project without a namespace file", func(t *testing.T, m fstest.MapFS) {
			delete(m, "projects/doma/namespace.yaml")
		}, "projects/doma/namespace.yaml"},
		{"a project missing from a listener", func(t *testing.T, m fstest.MapFS) {
			// The first listener only: the check reads each one.
			s := string(m[GatewayFile].Data)
			m[GatewayFile] = &fstest.MapFile{Data: []byte(strings.Replace(s,
				"values: [gateway, argocd, authos, doma, tosak-net, mail, monitoring]", "values: [gateway, argocd, authos, tosak-net, mail, monitoring]", 1))}
		}, "does not admit routes from doma"},
		{"a component missing from the deploy catalog", func(t *testing.T, m fstest.MapFS) {
			edit(t, m, AppsFile, `"doma-web"`, `"doma"`)
		}, "no entry doma-web"},
		{"a reloaded project outside Reloader's scope", func(t *testing.T, m fstest.MapFS) {
			edit(t, m, ReloaderFile, "--namespaces=alarmi,authos,doma,mail,redis,reloader", "--namespaces=alarmi,authos,mail,redis,reloader")
		}, "--namespaces does not name doma"},
		{"a reloaded project outside the core AppProject", func(t *testing.T, m fstest.MapFS) {
			edit(t, m, AppProjectsFile, "    - {server: https://kubernetes.default.svc, namespace: doma}\n", "")
		}, "doma has a Deployment Reloader restarts, but is not a destination"},
		{"a project without a LimitRange", func(t *testing.T, m fstest.MapFS) {
			edit(t, m, LimitRangesDir+"/kustomization.yaml", "  - doma\n", "")
		}, "core/limit-ranges/kustomization.yaml: does not list doma"},
		{"a LimitRange directory for another namespace", func(t *testing.T, m fstest.MapFS) {
			edit(t, m, LimitRangesDir+"/doma/kustomization.yaml", "namespace: doma\n", "namespace: authos\n")
		}, `core/limit-ranges/doma/kustomization.yaml: namespace "authos", want "doma"`},
		{"a LimitRange namespace outside the core AppProject", func(t *testing.T, m fstest.MapFS) {
			edit(t, m, AppProjectsFile, "    - {server: https://kubernetes.default.svc, namespace: doma}\n", "")
		}, "doma gets a LimitRange from core-limit-ranges, but is not a destination"},
		{"an element namespace no namespace file makes", func(t *testing.T, m fstest.MapFS) {
			delete(m, "core/redis/namespace.yaml")
		}, "namespace redis of core-redis is in no namespace file"},
		{"a rehearsal that syncs master", func(t *testing.T, m fstest.MapFS) {
			edit(t, m, RehearsalArgoCDFile, "        path: /spec/template/spec/source/targetRevision\n        value: rehearsal\n  - target:",
				"        path: /spec/template/spec/source/repoURL\n        value: rehearsal\n  - target:")
		}, "no replace of /spec/template/spec/source/targetRevision in the ApplicationSet projects"},
		{"rehearsed projects from another revision", func(t *testing.T, m fstest.MapFS) {
			edit(t, m, RehearsalArgoCDFile, "        path: /spec/generators/0/git/revision\n        value: rehearsal\n",
				"        path: /spec/generators/0/git/revision\n        value: HEAD\n")
		}, `the projects generator reads "HEAD"`},
		{"a rehearsed project live does not sync", func(t *testing.T, m fstest.MapFS) {
			edit(t, m, RehearsalArgoCDFile, "          - path: projects/mail/*/manifests/overlays/rehearsal\n",
				"          - path: projects/mail/*/manifests/overlays/rehearsal\n          - path: projects/imaps/*/manifests/overlays/rehearsal\n")
		}, "rehearses imaps, which the projects generator"},
		{"a rehearsed project without a rehearsal overlay", func(t *testing.T, m fstest.MapFS) {
			edit(t, m, RehearsalArgoCDFile, "          - path: projects/mail/*/manifests/overlays/rehearsal\n",
				"          - path: projects/mail/*/manifests/overlays/rehearsal\n          - path: projects/doma/*/manifests/overlays/rehearsal\n")
		}, "rehearses doma, which has no projects/doma/*/manifests/overlays/rehearsal"},
		{"a rehearsed project from the dev overlay", func(t *testing.T, m fstest.MapFS) {
			edit(t, m, RehearsalArgoCDFile, "          - path: projects/mail/*/manifests/overlays/rehearsal\n",
				"          - path: projects/mail/*/manifests/overlays/dev\n")
		}, `"projects/mail/*/manifests/overlays/dev" is not projects/<project>/*/manifests/overlays/rehearsal`},
		{"a Secret in a rehearsal overlay", func(t *testing.T, m fstest.MapFS) {
			edit(t, m, "projects/mail/stalwart/manifests/overlays/rehearsal/kustomization.yaml", "- ../../load-balancer\n",
				"- ../../load-balancer\n- ../../admin.enc.yaml\n")
		}, "a Secret: kluster secrets apply owns it"},
		{"an issued key a rehearsal would make fresh", func(t *testing.T, m fstest.MapFS) {
			edit(t, m, catalog.FileName, "    file: core/cert-manager/cloudflare-dns-token.enc.yaml\n    rehearsal: omit\n",
				"    file: core/cert-manager/cloudflare-dns-token.enc.yaml\n")
		}, "cert-manager/cloudflare-dns-token.api-token is issued"},
		{"a fresh copy of an omitted Secret", func(t *testing.T, m fstest.MapFS) {
			edit(t, m, catalog.FileName, "        kind: literal\n        value: tosak\n",
				"        kind: copy\n        from: argocd/argocd-notifications-secret.github-token\n")
		}, "copies argocd/argocd-notifications-secret.github-token, which a rehearsal does not make"},
		{"an issued key without its rehearsal item", func(t *testing.T, m fstest.MapFS) {
			edit(t, m, catalog.FileName, "        field: access_key_id\n        rehearsalItem: kluster/r2-backup-rehearsal-ro\n",
				"        field: access_key_id\n")
		}, "pg-cluster/r2-source-credentials.ACCESS_KEY_ID is issued"},
		{"an omit no rehearsal needs", func(t *testing.T, m fstest.MapFS) {
			edit(t, m, catalog.FileName, "    file: projects/authos/api/manifests/credentials.enc.yaml\n",
				"    file: projects/authos/api/manifests/credentials.enc.yaml\n    rehearsal: omit\n")
		}, "authos/credentials has rehearsal: omit, but no rehearsal namespace holds it"},
		{"a Client AppProject that admits every kind", func(t *testing.T, m fstest.MapFS) {
			edit(t, m, AppProjectsFile, "    - {group: apps, kind: Deployment}\n", "    - {group: '*', kind: '*'}\n")
		}, "AppProject alarmi admits */*"},
		{"a Client AppProject without a whitelist", func(t *testing.T, m fstest.MapFS) {
			edit(t, m, AppProjectsFile, "  namespaceResourceWhitelist:\n    - {group: apps, kind: Deployment}\n    - {group: '', kind: Service}\n"+
				"    - {group: '', kind: ConfigMap}\n    - {group: gateway.networking.k8s.io, kind: HTTPRoute}\n", "")
		}, "AppProject alarmi has no namespaceResourceWhitelist"},
		{"a Client AppProject with cluster-scoped kinds", func(t *testing.T, m fstest.MapFS) {
			edit(t, m, AppProjectsFile, "      namespace: alarmi\n  clusterResourceWhitelist: []\n",
				"      namespace: alarmi\n  clusterResourceWhitelist:\n    - {group: '', kind: Namespace}\n")
		}, "AppProject alarmi admits cluster-scoped kinds"},
		{"a Client AppProject that reads another repository", func(t *testing.T, m fstest.MapFS) {
			edit(t, m, AppProjectsFile, "    - https://github.com/stevetosak/alarmi.mk.git\n",
				"    - https://github.com/stevetosak/alarmi.mk.git\n    - https://github.com/stevetosak/hetzner-cloud-infra.git\n")
		}, "AppProject alarmi has sourceRepos"},
		{"a Client AppProject that writes another namespace", func(t *testing.T, m fstest.MapFS) {
			edit(t, m, AppProjectsFile, "      namespace: alarmi\n  clusterResourceWhitelist: []\n",
				"      namespace: alarmi\n    - server: https://kubernetes.default.svc\n      namespace: doma\n  clusterResourceWhitelist: []\n")
		}, "AppProject alarmi has destinations [alarmi doma]"},
		{"a Client without a namespace file", func(t *testing.T, m fstest.MapFS) {
			delete(m, ClientNamespaceFile("alarmi"))
		}, "clients/alarmi/namespace.yaml"},
		{"a Client namespace without Pod Security restricted", func(t *testing.T, m fstest.MapFS) {
			edit(t, m, ClientNamespaceFile("alarmi"), "pod-security.kubernetes.io/enforce: restricted\n", "pod-security.kubernetes.io/enforce: baseline\n")
		}, "does not carry pod-security.kubernetes.io/enforce: restricted"},
		{"a Client without a LimitRange", func(t *testing.T, m fstest.MapFS) {
			edit(t, m, LimitRangesDir+"/kustomization.yaml", "  - alarmi\n", "")
		}, "core/limit-ranges/kustomization.yaml: does not list alarmi"},
		{"a Client LimitRange without the client component", func(t *testing.T, m fstest.MapFS) {
			edit(t, m, LimitRangesDir+"/alarmi/kustomization.yaml", "components:\n  - ../client\n", "")
		}, "does not take the component ../client"},
		{"a Client on a shared listener", func(t *testing.T, m fstest.MapFS) {
			s := string(m[GatewayFile].Data)
			m[GatewayFile] = &fstest.MapFile{Data: []byte(strings.Replace(s,
				"values: [gateway, argocd, authos, doma, tosak-net, mail, monitoring]", "values: [gateway, argocd, authos, doma, tosak-net, mail, monitoring, alarmi]", 1))}
		}, "listener http has no hostname and admits the Client alarmi"},
		{"a Client listener that admits a second namespace", func(t *testing.T, m fstest.MapFS) {
			s := string(m[GatewayFile].Data)
			m[GatewayFile] = &fstest.MapFile{Data: []byte(strings.Replace(s, "values: [alarmi]", "values: [alarmi, doma]", 1))}
		}, "listener https-alarmi-mk admits [alarmi doma]"},
		{"a Client no listener admits", func(t *testing.T, m fstest.MapFS) {
			s := string(m[GatewayFile].Data)
			m[GatewayFile] = &fstest.MapFile{Data: []byte(strings.ReplaceAll(s, "values: [alarmi]", "values: [other]"))}
		}, "no listener admits the Client alarmi"},
		{"a Client host without a probe", func(t *testing.T, m fstest.MapFS) {
			edit(t, m, "core/monitoring/probes/public-hosts.yaml", "        - https://www.alarmi.mk/\n", "")
		}, "core/gateway/gateway.yaml: host www.alarmi.mk has no probe"},
		{"a Client outside Reloader's scope", func(t *testing.T, m fstest.MapFS) {
			edit(t, m, ReloaderFile, "--namespaces=alarmi,authos,doma,mail,redis,reloader", "--namespaces=authos,doma,mail,redis,reloader")
		}, "--namespaces does not name alarmi"},
		{"a Client outside the core AppProject", func(t *testing.T, m fstest.MapFS) {
			edit(t, m, AppProjectsFile, "    - {server: https://kubernetes.default.svc, namespace: alarmi}\n", "")
		}, "alarmi gets a LimitRange from core-limit-ranges, but is not a destination"},
		{"a Client in the deploy catalog", func(t *testing.T, m fstest.MapFS) {
			edit(t, m, AppsFile, "{\n", "{\n  \"alarmi\": { \"repo\": \"stevetosak/alarmi.mk\", \"tagPrefix\": \"v\" },\n")
		}, "names the Client alarmi; the deploy catalog is public"},
		{"a Client that is also a project", func(t *testing.T, m fstest.MapFS) {
			edit(t, m, ClientsAppSetFile, "{name: alarmi,", "{name: doma,")
		}, "doma is a Client and a project"},
		{"a Client repository that is not https", func(t *testing.T, m fstest.MapFS) {
			edit(t, m, ClientsAppSetFile, "repoURL: https://github.com/stevetosak/alarmi.mk.git", "repoURL: git@github.com:stevetosak/alarmi.mk.git")
		}, `repoURL "git@github.com:stevetosak/alarmi.mk.git" is not https://`},
		{"a rehearsed project's issued key without its rehearsal item", func(t *testing.T, m fstest.MapFS) {
			edit(t, m, catalog.FileName, "        field: password\n        rehearsalItem: kluster/mail-admin-rehearsal\n", "        field: password\n")
		}, "mail/admin.password is issued"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			m := repoFS(t)
			c.mut(t, m)
			errs := Check(m)
			for _, e := range errs {
				if strings.Contains(e.Error(), c.want) {
					return
				}
			}
			t.Fatalf("want a refusal containing %q, got %v", c.want, errs)
		})
	}
}
