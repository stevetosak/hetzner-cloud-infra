//go:build k3d

// The k3d test: run it through k3d-test.sh, which makes the cluster and sets
// K3D_KUBECONFIG. The controller runs in the test with the token of its own
// ServiceAccount, bound by the RBAC of core/nodes/node-controller.yaml, so a
// right it lacks fails the test. Most Nodes it acts on are made by hand and
// have no kubelet, which is what a dead machine looks like. One is a real
// agent whose container is frozen and thawed: its kubelet keeps running and
// loses the API server, which is what a pulled network cable looks like.
package nodecontroller

import (
	"bufio"
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"
	authnv1 "k8s.io/api/authentication/v1"
	authzv1 "k8s.io/api/authorization/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	storagev1 "k8s.io/api/storage/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	utilyaml "k8s.io/apimachinery/pkg/util/yaml"
	"k8s.io/client-go/informers"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/scheme"
	typedcorev1 "k8s.io/client-go/kubernetes/typed/core/v1"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/cache"
	"k8s.io/client-go/tools/clientcmd"
	"k8s.io/client-go/tools/record"
	"sigs.k8s.io/yaml"

	"github.com/stevetosak/hetzner-cloud-infra/tools/kluster/internal/deadnode"
)

const manifest = "../../../../core/nodes/node-controller.yaml"

func TestK3d(t *testing.T) {
	path := os.Getenv("K3D_KUBECONFIG")
	if path == "" {
		t.Skip("K3D_KUBECONFIG is not set; run k3d-test.sh")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Minute)
	defer cancel()
	adminCfg, err := clientcmd.BuildConfigFromFlags("", path)
	if err != nil {
		t.Fatal(err)
	}
	admin := kubernetes.NewForConfigOrDie(adminCfg)

	waitFor(t, ctx, 3*time.Minute, "three Ready agents and the server", func() (bool, error) {
		nodes, err := admin.CoreV1().Nodes().List(ctx, metav1.ListOptions{})
		if err != nil {
			return false, err
		}
		ready := 0
		for _, n := range nodes.Items {
			if isReady(&n) {
				ready++
			}
		}
		return ready == 4, nil
	})

	applyRBAC(t, ctx, admin)
	sa := saClient(t, ctx, admin, adminCfg)
	checkRights(t, ctx, sa)
	m := startController(t, ctx, sa)

	t.Run("a dead Worker with no volume goes out of service and keeps its Node", func(t *testing.T) {
		createNode(t, ctx, admin, "fake-a")
		waitOutOfService(t, ctx, admin, m, "fake-a")
		waitEvents(t, ctx, admin, "fake-a", EventTainted)
	})

	t.Run("a dead Worker with a VolumeAttachment is held", func(t *testing.T) {
		createAttachment(t, ctx, admin, "fake-b")
		createNode(t, ctx, admin, "fake-b")
		waitHeld(t, ctx, m, "fake-b", deadnode.VolumeAttached)
		waitEvents(t, ctx, admin, "fake-b", EventHeld)
		if n, err := admin.CoreV1().Nodes().Get(ctx, "fake-b", metav1.GetOptions{}); err != nil || hasTaint(n, deadnode.OutOfServiceTaint) {
			t.Fatalf("fake-b: err %v, or it was tainted while held", err)
		}
	})

	// Three agents are Ready; fake-a is out of service and no longer counts.
	t.Run("half the Workers down: every one is held", func(t *testing.T) {
		createNode(t, ctx, admin, "fake-c")
		createNode(t, ctx, admin, "fake-d")
		for _, n := range []string{"fake-b", "fake-c", "fake-d"} {
			waitHeld(t, ctx, m, n, deadnode.MassGuard)
		}
		for _, n := range []string{"fake-c", "fake-d"} {
			if err := admin.CoreV1().Nodes().Delete(ctx, n, metav1.DeleteOptions{}); err != nil {
				t.Fatal(err)
			}
		}
		waitHeld(t, ctx, m, "fake-b", deadnode.VolumeAttached)
	})

	t.Run("its provider reports it off: out of service with its volume", func(t *testing.T) {
		n, err := admin.CoreV1().Nodes().Get(ctx, "fake-b", metav1.GetOptions{})
		if err != nil {
			t.Fatal(err)
		}
		n.Spec.Taints = append(n.Spec.Taints, corev1.Taint{Key: deadnode.ShutdownTaint, Effect: corev1.TaintEffectNoSchedule})
		if _, err := admin.CoreV1().Nodes().Update(ctx, n, metav1.UpdateOptions{}); err != nil {
			t.Fatal(err)
		}
		waitOutOfService(t, ctx, admin, m, "fake-b")
	})

	t.Run("a Worker that loses its link comes back by itself", func(t *testing.T) {
		name := os.Getenv("K3D_LINK_NODE")
		if name == "" {
			t.Fatal("K3D_LINK_NODE is not set; run k3d-test.sh")
		}
		const profile = "tosak.net.node-restriction.kubernetes.io/site"
		before, err := admin.CoreV1().Nodes().Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			t.Fatal(err)
		}
		before.Labels[profile] = "ts1"
		if before, err = admin.CoreV1().Nodes().Update(ctx, before, metav1.UpdateOptions{}); err != nil {
			t.Fatal(err)
		}
		createPod(t, ctx, admin, "guest", name)

		// The agent's Node is named after its container.
		docker(t, ctx, "pause", name)
		thawed := false
		defer func() {
			if !thawed {
				docker(t, context.Background(), "unpause", name)
			}
		}()
		waitOutOfService(t, ctx, admin, m, name)
		waitFor(t, ctx, 2*time.Minute, "its pod force-deleted", func() (bool, error) {
			_, err := admin.CoreV1().Pods("default").Get(ctx, "guest", metav1.GetOptions{})
			return apierrors.IsNotFound(err), nil
		})

		docker(t, ctx, "unpause", name)
		thawed = true
		waitFor(t, ctx, 3*time.Minute, "it is Ready without the taint", func() (bool, error) {
			n, err := admin.CoreV1().Nodes().Get(ctx, name, metav1.GetOptions{})
			if err != nil {
				return false, err
			}
			return isReady(n) && !hasTaint(n, deadnode.OutOfServiceTaint), nil
		})
		after, err := admin.CoreV1().Nodes().Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if after.UID != before.UID || after.Labels[profile] != "ts1" {
			t.Errorf("the Node came back with UID %s and %s=%q, want UID %s and ts1", after.UID, profile, after.Labels[profile], before.UID)
		}
		waitEvents(t, ctx, admin, name, EventTainted, EventUntaint)
	})

	t.Run("the server and the agents are all in service at the end", func(t *testing.T) {
		nodes, err := admin.CoreV1().Nodes().List(ctx, metav1.ListOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if len(nodes.Items) != 6 {
			t.Errorf("%d Nodes, want the 4 of the cluster, fake-a and fake-b: nothing deletes a Node", len(nodes.Items))
		}
		for _, n := range nodes.Items {
			if !strings.HasPrefix(n.Name, "fake-") && hasTaint(&n, deadnode.OutOfServiceTaint) {
				t.Errorf("%s carries the out-of-service taint", n.Name)
			}
		}
	})
}

// applyRBAC makes the namespace and applies the ServiceAccount and the RBAC
// objects of the manifest; the Deployment is not needed here.
func applyRBAC(t *testing.T, ctx context.Context, c kubernetes.Interface) {
	t.Helper()
	if _, err := c.CoreV1().Namespaces().Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "nodes"}}, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(manifest)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	r := utilyaml.NewYAMLReader(bufio.NewReader(f))
	kinds := map[string]bool{}
	for {
		doc, err := r.Read()
		if err != nil {
			break
		}
		var tm metav1.TypeMeta
		if err := yaml.Unmarshal(doc, &tm); err != nil {
			t.Fatal(err)
		}
		switch tm.Kind {
		case "ServiceAccount":
			var o corev1.ServiceAccount
			must(t, yaml.Unmarshal(doc, &o))
			_, err = c.CoreV1().ServiceAccounts(o.Namespace).Create(ctx, &o, metav1.CreateOptions{})
		case "ClusterRole":
			var o rbacv1.ClusterRole
			must(t, yaml.Unmarshal(doc, &o))
			_, err = c.RbacV1().ClusterRoles().Create(ctx, &o, metav1.CreateOptions{})
		case "ClusterRoleBinding":
			var o rbacv1.ClusterRoleBinding
			must(t, yaml.Unmarshal(doc, &o))
			_, err = c.RbacV1().ClusterRoleBindings().Create(ctx, &o, metav1.CreateOptions{})
		default:
			continue
		}
		if err != nil {
			t.Fatalf("apply %s: %v", tm.Kind, err)
		}
		kinds[tm.Kind] = true
	}
	if len(kinds) != 3 {
		t.Fatalf("applied %v from %s, want a ServiceAccount, a ClusterRole and a ClusterRoleBinding", kinds, manifest)
	}
}

// saClient is a client that holds only the ServiceAccount's token.
func saClient(t *testing.T, ctx context.Context, admin kubernetes.Interface, adminCfg *rest.Config) kubernetes.Interface {
	t.Helper()
	exp := int64(3600)
	tok, err := admin.CoreV1().ServiceAccounts("nodes").CreateToken(ctx, "node-controller",
		&authnv1.TokenRequest{Spec: authnv1.TokenRequestSpec{ExpirationSeconds: &exp}}, metav1.CreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	cfg := rest.AnonymousClientConfig(adminCfg)
	cfg.BearerToken = tok.Status.Token
	return kubernetes.NewForConfigOrDie(cfg)
}

// checkRights proves the token is the ServiceAccount's and holds no more
// than the manifest gives it.
func checkRights(t *testing.T, ctx context.Context, c kubernetes.Interface) {
	t.Helper()
	for _, tc := range []struct {
		attr authzv1.ResourceAttributes
		want bool
	}{
		{authzv1.ResourceAttributes{Verb: "delete", Resource: "nodes"}, false},
		{authzv1.ResourceAttributes{Verb: "update", Resource: "nodes"}, true},
		{authzv1.ResourceAttributes{Verb: "create", Resource: "nodes"}, false},
		{authzv1.ResourceAttributes{Verb: "list", Resource: "pods"}, false},
		{authzv1.ResourceAttributes{Verb: "delete", Resource: "pods", Namespace: "kube-system"}, false},
		{authzv1.ResourceAttributes{Verb: "get", Resource: "secrets", Namespace: "kube-system"}, false},
		{authzv1.ResourceAttributes{Verb: "delete", Group: "storage.k8s.io", Resource: "volumeattachments"}, false},
	} {
		r, err := c.AuthorizationV1().SelfSubjectAccessReviews().Create(ctx,
			&authzv1.SelfSubjectAccessReview{Spec: authzv1.SelfSubjectAccessReviewSpec{ResourceAttributes: &tc.attr}}, metav1.CreateOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if r.Status.Allowed != tc.want {
			t.Errorf("can %s %s in %q: %v, want %v", tc.attr.Verb, tc.attr.Resource, tc.attr.Namespace, r.Status.Allowed, tc.want)
		}
	}
}

// startController runs the controller as main.go does, with short times.
func startController(t *testing.T, ctx context.Context, c kubernetes.Interface) *Metrics {
	t.Helper()
	factory := informers.NewSharedInformerFactory(c, 0)
	nodes := factory.Core().V1().Nodes()
	vas := factory.Storage().V1().VolumeAttachments()
	ni, vi := nodes.Informer(), vas.Informer()
	b := record.NewBroadcaster(record.WithContext(ctx))
	b.StartRecordingToSink(&typedcorev1.EventSinkImpl{Interface: c.CoreV1().Events("")})
	t.Cleanup(b.Shutdown)
	m := NewMetrics()
	ctl := New(c, nodes.Lister(), vas.Lister(), b.NewRecorder(scheme.Scheme, corev1.EventSource{Component: "node-controller"}),
		m, 20*time.Second, slog.New(slog.NewTextHandler(testWriter{t}, nil)))
	factory.Start(ctx.Done())
	if !cache.WaitForCacheSync(ctx.Done(), ni.HasSynced, vi.HasSynced) {
		t.Fatal("caches did not sync")
	}
	runCtx, stop := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { ctl.Run(runCtx, 2*time.Second); close(done) }()
	t.Cleanup(func() { stop(); <-done })
	return m
}

func createNode(t *testing.T, ctx context.Context, c kubernetes.Interface, name string) {
	t.Helper()
	n := &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: name, Labels: map[string]string{"node.kubernetes.io/exclude-from-external-load-balancers": "true"}},
		Spec:       corev1.NodeSpec{ProviderID: "kluster://test/" + name},
	}
	if _, err := c.CoreV1().Nodes().Create(ctx, n, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
}

// createPod binds a pod to the Node itself, past the scheduler. It need not
// run: what counts is that it is gone from the API.
func createPod(t *testing.T, ctx context.Context, c kubernetes.Interface, name, node string) {
	t.Helper()
	p := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: name},
		Spec:       corev1.PodSpec{NodeName: node, Containers: []corev1.Container{{Name: "pause", Image: "registry.k8s.io/pause:3.10"}}},
	}
	waitFor(t, ctx, time.Minute, "the default ServiceAccount", func() (bool, error) {
		_, err := c.CoreV1().ServiceAccounts("default").Get(ctx, "default", metav1.GetOptions{})
		return err == nil, nil
	})
	if _, err := c.CoreV1().Pods("default").Create(ctx, p, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
}

func docker(t *testing.T, ctx context.Context, args ...string) {
	t.Helper()
	if out, err := exec.CommandContext(ctx, "docker", args...).CombinedOutput(); err != nil {
		t.Fatalf("docker %s: %v: %s", strings.Join(args, " "), err, out)
	}
}

func createAttachment(t *testing.T, ctx context.Context, c kubernetes.Interface, node string) {
	t.Helper()
	pv := "pv-" + node
	va := &storagev1.VolumeAttachment{
		ObjectMeta: metav1.ObjectMeta{Name: "va-" + node},
		Spec: storagev1.VolumeAttachmentSpec{
			Attacher: "test.csi.example.com", NodeName: node,
			Source: storagev1.VolumeAttachmentSource{PersistentVolumeName: &pv},
		},
	}
	if _, err := c.StorageV1().VolumeAttachments().Create(ctx, va, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
}

// waitOutOfService waits until the Node carries the taint and the metric
// tells of it; the Node itself must be there the whole time.
func waitOutOfService(t *testing.T, ctx context.Context, c kubernetes.Interface, m *Metrics, node string) {
	t.Helper()
	waitFor(t, ctx, 4*time.Minute, node+" out of service", func() (bool, error) {
		n, err := c.CoreV1().Nodes().Get(ctx, node, metav1.GetOptions{})
		if err != nil {
			return false, err
		}
		return hasTaint(n, deadnode.OutOfServiceTaint) && testutil.ToFloat64(m.outOfService.WithLabelValues(node)) == 1, nil
	})
}

func waitHeld(t *testing.T, ctx context.Context, m *Metrics, node string, why deadnode.Reason) {
	t.Helper()
	waitFor(t, ctx, 4*time.Minute, fmt.Sprintf("%s held (%s)", node, why), func() (bool, error) {
		return testutil.ToFloat64(m.held.WithLabelValues(node, string(why))) == 1, nil
	})
}

func waitEvents(t *testing.T, ctx context.Context, c kubernetes.Interface, node string, reasons ...string) {
	t.Helper()
	waitFor(t, ctx, time.Minute, fmt.Sprintf("Events %v on %s", reasons, node), func() (bool, error) {
		evs, err := c.CoreV1().Events("default").List(ctx, metav1.ListOptions{FieldSelector: "involvedObject.name=" + node})
		if err != nil {
			return false, err
		}
		seen := map[string]bool{}
		for _, e := range evs.Items {
			if e.Source.Component == "node-controller" {
				seen[e.Reason] = true
			}
		}
		for _, r := range reasons {
			if !seen[r] {
				return false, nil
			}
		}
		return true, nil
	})
}

func waitFor(t *testing.T, ctx context.Context, timeout time.Duration, what string, ok func() (bool, error)) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	start := time.Now()
	for {
		done, err := ok()
		if err != nil {
			t.Fatalf("waiting for %s: %v", what, err)
		}
		if done {
			t.Logf("%s after %s", what, time.Since(start).Round(time.Second))
			return
		}
		if time.Now().After(deadline) || ctx.Err() != nil {
			t.Fatalf("no %s within %s", what, timeout)
		}
		time.Sleep(time.Second)
	}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// testWriter sends the controller's log to the test's.
type testWriter struct{ t *testing.T }

func (w testWriter) Write(p []byte) (int, error) {
	w.t.Log(strings.TrimRight(string(p), "\n"))
	return len(p), nil
}
