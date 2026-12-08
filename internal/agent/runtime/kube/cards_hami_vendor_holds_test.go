package kube

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/agent/runtime/kube/kubeapi"
)

// Other pods' HAMi allocations are shown on the platform's card, translated
// from HAMi's name, with the vendor's measure of compute; the kubelet's
// device ID of such a pod is not read as a card number.
func TestHAMiVendorHoldersAreShownOnThePlatformsCard(t *testing.T) {
	cases := hamiVendorCases()
	for _, tc := range []struct {
		c      hamiVendorCase
		alloc  string
		device string
		want   string
	}{
		{cases[0], "DCU-2,DCU,32760,50:;", "DCU-2-fake-3", "Pod team/train (32760 MiB, 50% of the compute)"},
		{cases[3], "0A1B2C3D-00000003-26249033-82528485-104301E3,Ascend910B3,16384,0:;", "0A1B2C3D-00000003-26249033-82528485-104301E3-1", "Pod team/train (16384 MiB)"},
		{cases[6], "5c8a1f00d7e3b003,AMD Instinct MI300X,98296,152:;", "0000:e3:00.0#1", "Pod team/train (98296 MiB, 152 compute units)"},
	} {
		t.Run(tc.c.name, func(t *testing.T) {
			r, s := newHAMiVendorRig(t, tc.c)
			r.externalPod(t, "team", "train", "", nil, nil)
			r.srv.UpdatePod("team", "train", func(p *kubeapi.Pod) {
				p.Spec.NodeName = testNode
				p.Metadata.Annotations = map[string]string{s.allocKey: tc.alloc, hamiBindPhase: "success"}
			})
			r.kubelet.allocate("team", "train", s.resource, []string{tc.device})
			holders, err := r.d.cards.holders(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if len(holders) != 1 || len(holders[tc.c.ours[2]]) != 1 || holders[tc.c.ours[2]][0].Name != tc.want {
				t.Fatalf("holders = %+v, want %q on %s", holders, tc.want, tc.c.ours[2])
			}
		})
	}
}

// A pod only the kubelet knows of holds a card outside HAMi's books, also on
// the resources the classifier does not call cards (hygon.com/hcunum,
// kunlunxin.com/vxpu) and through an AMD device ID that names the PCI
// address: it is shown on the platform's card, and that card is not borrowed.
func TestHAMiVendorKubeletOnlyHoldersKeepTheCard(t *testing.T) {
	cases := hamiVendorCases()
	for _, c := range []hamiVendorCase{cases[0], cases[2], cases[5], cases[6]} {
		t.Run(c.name, func(t *testing.T) {
			r, s := newHAMiVendorRig(t, c)
			r.kubelet.mu.Lock()
			r.kubelet.extra = append(r.kubelet.extra, podAlloc("ml", "legacy", s.resource, s.kubeletID(s.cards[1], 3)))
			r.kubelet.mu.Unlock()
			holders, err := r.d.cards.holders(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if h := holders[c.ours[1]]; len(holders) != 1 || len(h) != 1 || h[0].Name != "Pod ml/legacy" {
				t.Fatalf("holders = %+v, want Pod ml/legacy on %s", holders, c.ours[1])
			}
			if _, err := r.d.Run(context.Background(), spec("gpuworks-aaaaaaaaaaaa", 1)); err == nil || !strings.Contains(err.Error(), "outside HAMi's books") {
				t.Fatalf("Run = %v", err)
			}
			if holds := r.holdPods(); len(holds) != 0 {
				t.Fatalf("hold pods = %v", holds)
			}
		})
	}
}

// A hold pod found on the node, whose card HAMi's books match by number, is
// the card's only if its container has that card's device nodes: one an
// agent created and stopped before checking is not, and a restarted agent
// deletes it. One whose container cannot be read keeps its card. Each
// container is read once, however often the hold pods are scanned, and one
// that could not be read is tried again after a while.
func TestHAMiNumberedHoldPodIsCheckedWhenFound(t *testing.T) {
	for _, tc := range []struct {
		name     string
		phys     map[string]int // the device nodes the hold pod has
		readErr  bool
		wantHeld bool
	}{
		{name: "the card's device nodes", wantHeld: true},
		{name: "another card's device nodes", phys: map[string]int{"DCU-1": 2, "DCU-2": 1}},
		{name: "container cannot be read", phys: map[string]int{"DCU-1": 2, "DCU-2": 1}, readErr: true, wantHeld: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, s := newHAMiVendorRig(t, hamiVendorCases()[0]) // Hygon, DCU-<index>
			ctx := context.Background()
			if _, err := r.d.Run(ctx, spec("gpuworks-aaaaaaaaaaaa", 1)); err != nil {
				t.Fatal(err)
			}
			hold := r.holdPods()
			if len(hold) != 1 || s.checked != 1 {
				t.Fatalf("hold pods %v, device checks %d; want one of each", hold, s.checked)
			}
			s.mu.Lock()
			s.phys = tc.phys
			s.mu.Unlock()
			// The restart.
			d2 := New(r.d.o)
			if ok, err := d2.Detect(ctx); !ok || err != nil {
				t.Fatal(err)
			}
			d2.cards.holdCards = s.holdCards
			if tc.readErr {
				d2.cards.holdCards = func(context.Context, kubeapi.Pod) (map[int]bool, error) {
					s.mu.Lock()
					s.checked++
					s.mu.Unlock()
					return nil, fmt.Errorf("exec refused")
				}
			}
			if err := d2.cards.load(ctx); err != nil {
				t.Fatal(err)
			}
			if s.checked != 2 {
				t.Fatalf("device checks = %d, want the found hold pod read once", s.checked)
			}
			if held := d2.cards.held[r.cardsByIndex()[1]] != ""; held != tc.wantHeld {
				t.Fatalf("held = %v, want card 1 held %v", d2.cards.held, tc.wantHeld)
			}
			if left := r.holdPods(); (len(left) == 1) != tc.wantHeld {
				t.Fatalf("hold pods = %v, want kept %v", left, tc.wantHeld)
			}
			if !tc.wantHeld {
				return
			}
			// Scanning again reuses what was read; a failed read is tried
			// again only after a while.
			if _, err := d2.cards.scan(ctx, d2.cards.view); err != nil {
				t.Fatal(err)
			}
			if s.checked != 2 {
				t.Fatalf("device checks after a second scan = %d, want 2", s.checked)
			}
			later := time.Now().Add(holdReadRetry)
			d2.cards.now = func() time.Time { return later }
			if _, err := d2.cards.scan(ctx, d2.cards.view); err != nil {
				t.Fatal(err)
			}
			want := 2
			if tc.readErr {
				want = 3
			}
			if s.checked != want {
				t.Fatalf("device checks a while later = %d, want %d", s.checked, want)
			}
		})
	}
}

// A hold pod whose container could not be read at the borrow is not the
// card's, even when deleting it fails and it stays on the node.
func TestHAMiUncheckedHoldPodThatOutlivesItsDeletionHoldsNothing(t *testing.T) {
	r, s := newHAMiVendorRig(t, hamiVendorCases()[0]) // Hygon, DCU-<index>
	r.d.cards.holdCards = func(context.Context, kubeapi.Pod) (map[int]bool, error) {
		s.mu.Lock()
		s.checked++
		s.mu.Unlock()
		return nil, fmt.Errorf("exec refused")
	}
	r.srv.FailNext["DELETE /api/v1/namespaces/"+testNS+"/pods/"+holdPrefix] = 500
	_, err := r.d.Run(context.Background(), spec("gpuworks-aaaaaaaaaaaa", 1))
	if err == nil || !strings.Contains(err.Error(), "exec refused") {
		t.Fatalf("Run = %v", err)
	}
	if len(r.holdPods()) != 1 || s.checked == 0 {
		t.Fatalf("hold pods %v, device checks %d; want the undeleted hold pod checked", r.holdPods(), s.checked)
	}
	if len(r.d.cards.held) != 0 {
		t.Fatalf("held = %v", r.d.cards.held)
	}
}

// A node the platform cannot borrow through HAMi for now still names the
// cards of the hold pods borrowed before, by its registration (another pod
// split a card, and HAMi's Hygon plugin registers fewer shares) or, with no
// registration left, by the names last seen: the card an instance runs on
// is held for another mode and kept, not returned. A probe that fails on
// that round is an error, not a view without names.
func TestHAMiHoldPodsStayNamedWhileTheNodeIsRefused(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(r *rig, s *hamiSim)
	}{{
		name: "fewer shares registered",
		edit: func(r *rig, s *hamiSim) {
			r.srv.SetNodeAnnotation(testNode, s.key, strings.Replace(s.reg, "HCU-SN0A01,4,", "HCU-SN0A01,3,", 1))
		},
	}, {
		name: "HAMi uninstalled",
		edit: func(r *rig, s *hamiSim) {
			r.srv.UpdateNode(testNode, func(n *kubeapi.Node) {
				delete(n.Metadata.Annotations, s.key)
				delete(n.Status.Capacity, s.resource)
				delete(n.Status.Allocatable, s.resource)
			})
		},
	}} {
		t.Run(tc.name, func(t *testing.T) {
			c := hamiVendorCases()[2] // Hygon, HAMi v2.11 with k8s-hcu-device-plugin
			r, s := newHAMiVendorRig(t, c)
			ctx := context.Background()
			if _, err := r.d.Run(ctx, spec("gpuworks-aaaaaaaaaaaa", 1)); err != nil {
				t.Fatal(err)
			}
			hold := r.holdPods()
			if len(hold) != 1 {
				t.Fatalf("hold pods = %v", hold)
			}
			tc.edit(r, s)
			probe := r.d.cards.cards
			r.d.cards.cards = func(context.Context) (map[int]string, error) { return nil, fmt.Errorf("probe failed") }
			if _, err := r.d.cards.refresh(ctx); err == nil || !strings.Contains(err.Error(), "probe failed") {
				t.Fatalf("refresh with a failing probe = %v", err)
			}
			r.d.cards.cards = probe
			if v, err := r.d.cards.refresh(ctx); err != nil || v.signature() == "hami:"+s.resource {
				t.Fatalf("view = %s %q, %v", v.signature(), v.shared, err)
			}
			if st := r.d.cards.stale[c.ours[1]]; st.pod != hold[0] || len(r.d.cards.stale) != 1 {
				t.Fatalf("stale = %v, want card %s held by %s", r.d.cards.stale, c.ours[1], hold[0])
			}
			r.d.cards.sweep(ctx)
			if left := r.holdPods(); len(left) != 1 {
				t.Fatalf("hold pods after a sweep = %v; the card an instance runs on was returned", left)
			}
		})
	}
}
