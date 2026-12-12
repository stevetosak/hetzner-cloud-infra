package deadnode

import (
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
)

var now = time.Date(2026, 11, 24, 20, 0, 0, 0, time.UTC)

func ago(d time.Duration) time.Time { return now.Add(-d) }

// ready is a Ready Worker; down is one not Ready since d ago.
func ready(name string) Node { return Node{Name: name, Ready: true, Since: ago(48 * time.Hour)} }
func down(name string, d time.Duration) Node {
	return Node{Name: name, Since: ago(d)}
}

// cluster is two Ready Workers and the Control Plane around the Nodes under
// test, so the mass guard holds for one Worker down.
func cluster(nodes ...Node) []Node {
	return append([]Node{
		{Name: "k8s-cp", ControlPlane: true, Ready: true, Since: ago(48 * time.Hour)},
		ready("k8swk1"), ready("k8swk2"),
	}, nodes...)
}

type kr struct {
	Kind   Kind
	Node   string
	Reason Reason
}

func kinds(as []Action) []kr {
	var out []kr
	for _, a := range as {
		out = append(out, kr{a.Kind, a.Node, a.Reason})
	}
	return out
}

func TestDecide(t *testing.T) {
	out := func(n Node) Node { n.OutOfService = true; return n }
	withVolumes := func(n Node, v int) Node { n.Volumes = v; return n }
	off := func(n Node) Node { n.ProviderOff = true; return n }
	paused := func(n Node, v string) Node { n.Pause = v; return n }

	tests := []struct {
		name  string
		nodes []Node
		want  []kr
	}{
		{"every Worker Ready: nothing", cluster(ready("k8swk3")), nil},
		{"not Ready for 1 ns under 20m: not yet due", cluster(down("ts1", 20*time.Minute-time.Nanosecond)), nil},
		{"Ready condition changed in the future: not due", cluster(down("ts1", -time.Hour)), nil},
		{"not Ready for 20m with no volume: taint", cluster(down("ts1", 20*time.Minute)),
			[]kr{{Taint, "ts1", NoVolume}}},
		{"the Control Plane down for an hour: never touched", []Node{
			{Name: "k8s-cp", ControlPlane: true, Since: ago(time.Hour)},
			ready("k8swk1"), ready("k8swk2"), ready("k8swk3"),
		}, nil},
		{"a VolumeAttachment and no provider report: held", cluster(withVolumes(down("k8swk3", time.Hour), 1)),
			[]kr{{Hold, "k8swk3", VolumeAttached}}},
		{"a VolumeAttachment and the provider reports it off: taint", cluster(off(withVolumes(down("k8swk3", time.Hour), 2))),
			[]kr{{Taint, "k8swk3", ProviderReportsOff}}},
		{"the provider reports it off and no volume: provider-off wins", cluster(off(down("k8swk3", time.Hour))),
			[]kr{{Taint, "k8swk3", ProviderReportsOff}}},
		{"paused until later: held", cluster(paused(down("ts1", time.Hour), "2026-11-24T21:00:00Z")),
			[]kr{{Hold, "ts1", Paused}}},
		{"a pause with an offset is read as its instant: 21:30+02:00 ended at 19:30Z", cluster(paused(down("ts1", time.Hour), "2026-11-24T21:30:00+02:00")),
			[]kr{{Taint, "ts1", NoVolume}}},
		{"a pause with an offset is read as its instant: 22:30+02:00 ends at 20:30Z", cluster(paused(down("ts1", time.Hour), "2026-11-24T22:30:00+02:00")),
			[]kr{{Hold, "ts1", Paused}}},
		{"a pause that ended: taint", cluster(paused(down("ts1", time.Hour), "2026-11-24T19:59:59Z")),
			[]kr{{Taint, "ts1", NoVolume}}},
		{"a pause that cannot be read: held", cluster(paused(down("ts1", time.Hour), "tomorrow")),
			[]kr{{Hold, "ts1", PauseInvalid}}},
		{"a pause is not read before the Worker is due", cluster(paused(down("ts1", time.Minute), "tomorrow")), nil},
		{"one of three Workers down: acts", []Node{ready("a"), ready("b"), down("c", time.Hour)},
			[]kr{{Taint, "c", NoVolume}}},
		{"two of four Workers down: both held", []Node{ready("a"), ready("b"), down("c", time.Hour), down("d", time.Hour)},
			[]kr{{Hold, "c", MassGuard}, {Hold, "d", MassGuard}}},
		{"two of five Workers down: both act", []Node{ready("a"), ready("b"), ready("e"), down("c", time.Hour), down("d", time.Hour)},
			[]kr{{Taint, "c", NoVolume}, {Taint, "d", NoVolume}}},
		{"a Worker not yet due still counts as not Ready", []Node{ready("a"), down("b", time.Minute), down("c", time.Hour)},
			[]kr{{Hold, "c", MassGuard}}},
		{"the Control Plane is not counted in the mass guard", []Node{
			{Name: "k8s-cp", ControlPlane: true, Ready: true}, ready("a"), down("b", time.Hour),
		}, []kr{{Hold, "b", MassGuard}}},
		{"a paused Worker counts as not Ready", []Node{ready("a"), ready("b"),
			paused(down("c", time.Hour), "2026-11-25T00:00:00Z"), down("d", time.Hour)},
			[]kr{{Hold, "c", Paused}, {Hold, "d", MassGuard}}},
		{"out of service and still not Ready: nothing, however long", cluster(out(down("ts1", 30*24*time.Hour))), nil},
		{"out of service, then paused: nothing to hold", cluster(paused(out(down("ts1", time.Hour)), "2026-11-25T00:00:00Z")), nil},
		{"out of service with a volume still attached: nothing", cluster(off(withVolumes(out(down("k8swk3", time.Hour)), 1))), nil},
		{"out of service and Ready again: untaint", cluster(out(ready("ts1"))),
			[]kr{{Untaint, "ts1", ReadyAgain}}},
		{"Ready again while half the Workers are down: still untaint", []Node{out(ready("a")), down("b", time.Minute), down("c", time.Minute)},
			[]kr{{Untaint, "a", ReadyAgain}}},
		{"a Worker out of service does not count: the next one down still acts", []Node{ready("a"), ready("b"),
			out(down("ts1", 24*time.Hour)), down("c", time.Hour)},
			[]kr{{Taint, "c", NoVolume}}},
		{"a Worker out of service does not count: one of two left is held", []Node{ready("a"),
			out(down("ts1", 24*time.Hour)), down("c", time.Hour)},
			[]kr{{Hold, "c", MassGuard}}},
		{"a Worker out of service that is Ready again counts as Ready", []Node{ready("a"), out(ready("ts1")), down("c", time.Hour)},
			[]kr{{Taint, "c", NoVolume}, {Untaint, "ts1", ReadyAgain}}},
		{"actions come in the order of the names", []Node{ready("a"), ready("b"), ready("c"),
			down("z", time.Hour), withVolumes(down("m", time.Hour), 1)},
			[]kr{{Hold, "m", VolumeAttached}, {Taint, "z", NoVolume}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := kinds(Decide(tt.nodes, now, DefaultAfter))
			if diff := cmp.Diff(tt.want, got); diff != "" {
				t.Errorf("Decide (-want +got):\n%s", diff)
			}
		})
	}
}

// The detail is what the operator reads in the log, the Event and the alert:
// it names the reason and, after a pause, when the pause ended.
func TestDecideDetail(t *testing.T) {
	n := down("ts1", 25*time.Minute)
	n.Pause = "2026-11-24T19:30:00Z"
	got := Decide(cluster(n), now, DefaultAfter)
	if len(got) != 1 {
		t.Fatalf("got %d actions, want 1: %v", len(got), got)
	}
	for _, want := range []string{"ts1", "25m0s", "no-volume", "after its pause ended at 2026-11-24T19:30:00Z", "out-of-service"} {
		if !strings.Contains(got[0].Detail, want) {
			t.Errorf("detail %q lacks %q", got[0].Detail, want)
		}
	}

	m := []Node{ready("a"), down("b", time.Hour), down("c", time.Hour)}
	if d := Decide(m, now, DefaultAfter)[0].Detail; !strings.Contains(d, "only 1 of 3 Workers in service are Ready") {
		t.Errorf("mass-guard detail %q does not count the Workers", d)
	}
}

// Decide does not reorder or change the caller's slice.
func TestDecideKeepsInput(t *testing.T) {
	in := []Node{down("z", time.Hour), ready("a"), ready("b")}
	keep := append([]Node(nil), in...)
	Decide(in, now, DefaultAfter)
	if diff := cmp.Diff(keep, in); diff != "" {
		t.Errorf("input changed (-before +after):\n%s", diff)
	}
}

func TestParsePause(t *testing.T) {
	if got, err := ParsePause(""); err != nil || !got.IsZero() {
		t.Errorf(`ParsePause("") = %v, %v; want zero, nil`, got, err)
	}
	if got, err := ParsePause("2026-11-25T18:00:00Z"); err != nil || !got.Equal(time.Date(2026, 11, 25, 18, 0, 0, 0, time.UTC)) {
		t.Errorf("ParsePause = %v, %v", got, err)
	}
	if _, err := ParsePause("2026-11-25 18:00"); err == nil || !strings.Contains(err.Error(), PauseAnnotation) {
		t.Errorf("ParsePause of a bad value: err = %v, want one that names the annotation", err)
	}
}
