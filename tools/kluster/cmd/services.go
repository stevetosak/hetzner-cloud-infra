package cmd

import (
	"context"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/stevetosak/hetzner-cloud-infra/tools/kluster/internal/bitwarden"
	"github.com/stevetosak/hetzner-cloud-infra/tools/kluster/internal/catalog"
	"github.com/stevetosak/hetzner-cloud-infra/tools/kluster/internal/coreset"
	"github.com/stevetosak/hetzner-cloud-infra/tools/kluster/internal/pgcluster"
	"github.com/stevetosak/hetzner-cloud-infra/tools/kluster/internal/secrets"
	"github.com/stevetosak/hetzner-cloud-infra/tools/kluster/internal/seed"
	"github.com/stevetosak/hetzner-cloud-infra/tools/kluster/internal/sops"
	"github.com/stevetosak/hetzner-cloud-infra/tools/kluster/internal/stage"
)

var seedFlags struct {
	timeout time.Duration
	diffDir string
}

func init() {
	servicesSeedCmd.Flags().DurationVar(&seedFlags.timeout, "timeout", 20*time.Minute, "how long core-healthy and lb-address wait")
	servicesSeedCmd.Flags().StringVar(&seedFlags.diffDir, "diff-dir", "", "Plan Mode: write each core Application's full diff to this directory")
	servicesCmd.AddCommand(servicesCheckCmd, servicesSeedCmd)
	rootCmd.AddCommand(servicesCmd)
}

var servicesCmd = &cobra.Command{
	Use:   "services",
	Short: "What ArgoCD syncs from core/ and projects/ (ADR 0010)",
}

var servicesCheckCmd = &cobra.Command{
	Use:   "check",
	Short: "Prove the synced files agree with each other; reads files only (CI runs it)",
	Long: "Refuses a core kustomization that lists what only the seed or kluster applies " +
		"(CRDs, Namespaces, *.enc.yaml, pg-cluster.yaml, values), a rehearsal element the main " +
		"core list does not have, and a project in the projects generator that lacks its " +
		"AppProject, namespace file, Gateway listeners, deploy catalog entry or Reloader scope; " +
		"a Client in the clients ApplicationSet whose AppProject is wider than its repository, namespace " +
		"and kinds, whose namespace is not Pod Security restricted, that lacks its LimitRange and quota, " +
		"its own Gateway listeners or Reloader scope, or that is in the public deploy catalog (ADR 0015); " +
		"and a host of a synced HTTPRoute or a Client listener with no Probe target, or a Probe target " +
		"no such host serves (ADR 0011).",
	Args: cobra.NoArgs,
	RunE: func(cmd *cobra.Command, _ []string) error {
		root, err := repositoryRoot(cmd)
		if err != nil {
			return err
		}
		fsys := os.DirFS(root)
		if errs := coreset.Check(fsys); len(errs) > 0 {
			for _, e := range errs {
				fmt.Fprintln(cmd.ErrOrStderr(), "refused:", e)
			}
			return fmt.Errorf("%d problem(s) in the synced files", len(errs))
		}
		core, err := coreset.Core(fsys)
		if err != nil {
			return err
		}
		projects, err := coreset.Projects(fsys)
		if err != nil {
			return err
		}
		clients, err := coreset.Clients(fsys)
		if err != nil {
			return err
		}
		fmt.Fprintf(cmd.OutOrStdout(), "%d core Application(s), %d project(s) and %d Client(s) checked: the synced files agree\n",
			len(core), len(projects), len(clients))
		return nil
	},
}

var servicesSeedCmd = &cobra.Command{
	Use:   "seed",
	Short: "Seed the CRDs, Namespaces and Secrets, install ArgoCD, wait for core and check the zone",
	Long: "Applies what ArgoCD cannot or must not own (ADR 0010, Amendment 2026-10-22): every " +
		"core/*/crds.yaml and namespace file and the Secrets, from the working tree; then the build " +
		"of core/argocd at the revision this environment's ArgoCD reads (live: the core " +
		"ApplicationSet's targetRevision; a rehearsal: branch rehearsal, put there with " +
		"`git push -f origin HEAD:rehearsal`). Then it waits until every core Application is " +
		"Synced and Healthy and the Gateway has its address, and refuses success while an A " +
		"record of a synced route points elsewhere; it writes no DNS record. A rehearsal makes " +
		"its Secrets fresh and leaves out each one marked rehearsal: omit. Plan Mode prints, " +
		"besides, what each core Application's first sync would change. kubectl runs on the " +
		"Control Plane.",
	Args: cobra.NoArgs,
	RunE: func(cmd *cobra.Command, _ []string) error {
		return run(cmd, func(ctx context.Context, a *app) error { return a.seed(ctx, cmd) })
	},
}

func (a *app) seed(ctx context.Context, cmd *cobra.Command) error {
	if seedFlags.diffDir != "" && a.mode.Apply {
		return fmt.Errorf("--diff-dir is for Plan Mode")
	}
	root, cat, err := a.repository(ctx)
	if err != nil {
		return err
	}
	synced, err := a.exportSynced(ctx, root)
	if err != nil {
		return err
	}
	defer synced.remove()
	if synced.head != synced.commit {
		fmt.Fprintf(a.out, "note: HEAD is %s, not %s: what ArgoCD owns is built from %s\n", synced.head[:12], synced.commit[:12], synced.rev)
	}
	plan, err := a.seedPlan(ctx, bitwarden.New(cmd.ErrOrStderr()), root, cat, synced.dir, seedFlags.timeout)
	if err != nil {
		return err
	}
	return a.onControlPlane(ctx, func(cp *stage.Host) error {
		if cp == nil {
			return stage.PlanNew(ctx, plan.Stages, a.cfg.ControlPlane.Name, a.out)
		}
		if err := stage.Run(ctx, plan.Stages, cp, stage.Options{Apply: a.mode.Apply, Out: a.out}); err != nil {
			return err
		}
		if a.mode.Apply {
			return nil
		}
		fmt.Fprintln(a.out, "What each core Application's sync would change (information only; ArgoCD applies it):")
		return plan.Diffs(ctx, cp, a.out, seedFlags.diffDir)
	})
}

// syncedTree is an export of the revision this environment's ArgoCD reads.
type syncedTree struct {
	rev, commit, head, dir string
}

func (t *syncedTree) remove() { _ = os.RemoveAll(t.dir) }

// exportSynced fetches the revision this environment's ArgoCD reads (live:
// the core ApplicationSet's targetRevision; a rehearsal: branch rehearsal)
// and exports it.
func (a *app) exportSynced(ctx context.Context, root string) (*syncedTree, error) {
	rehearsal := !a.env.IsLive()
	repo := gitRepo{root: root}
	rev, err := coreset.TargetRevision(os.DirFS(root), rehearsal)
	if err != nil {
		return nil, err
	}
	dir, err := os.MkdirTemp("", "kluster-seed-")
	if err != nil {
		return nil, err
	}
	t := &syncedTree{rev: rev, dir: dir}
	if t.commit, err = seed.Export(ctx, repo.run, rev, dir); err != nil {
		t.remove()
		if rehearsal {
			return nil, fmt.Errorf("%w; a rehearsal syncs branch %s: git push -f origin HEAD:%s", err, rev, rev)
		}
		return nil, err
	}
	head, err := repo.run(ctx, "rev-parse", "HEAD")
	if err != nil {
		t.remove()
		return nil, err
	}
	t.head = strings.TrimSpace(string(head))
	fmt.Fprintf(a.out, "ArgoCD reads %s, at %s; CRDs, Namespaces and Secrets come from the working tree\n", rev, t.commit[:12])
	return t, nil
}

// seedPlan builds the seed from the working tree at root and the export at
// synced. It reads the zone token now; the Secrets' values are read when
// their Stage runs (or by Plan.Readable).
func (a *app) seedPlan(ctx context.Context, bw *bitwarden.Client, root string, cat *catalog.Catalog, synced string, timeout time.Duration) (*seed.Plan, error) {
	rehearsal := !a.env.IsLive()
	in := seed.Inputs{Rehearsal: rehearsal, WorkTree: root, Synced: synced, Catalog: cat,
		Timeout: timeout, Poll: 10 * time.Second}
	if !rehearsal {
		// Live applies each file's values; a rehearsal reads no file.
		sopsConfig, err := a.cfg.Path(a.cfg.Secrets.SopsConfig)
		if err != nil {
			return nil, err
		}
		bin := sops.New(a.cfg.Versions.Sops, sopsConfig)
		if err := bin.CheckVersion(ctx); err != nil {
			return nil, err
		}
		in.Store = secrets.NewStore(cat, bin, secrets.NewBitwarden(bw).AgeKey)
	} else {
		in.Vault = secrets.NewBitwarden(bw)
		as, _, err := pgcluster.Stores(root, false)
		if err != nil {
			return nil, err
		}
		in.RehearsalBucket = as.Bucket
	}
	svc := a.cfg.Services
	item, err := bw.Item(ctx, svc.ZoneTokenItem)
	if err != nil {
		return nil, err
	}
	token, err := item.Field(svc.ZoneTokenField)
	if err != nil {
		return nil, err
	}
	in.Zone = &seed.Cloudflare{Zone: svc.Zone, Token: token}
	return seed.Build(in)
}
