package kube

import (
	"context"
	"fmt"
	"maps"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/agent/runtime/kube/kubeapi"
	"gpuworks.ai/gpuworks/internal/agent/runtime/kube/kubeapi/kubefake"
)

// hamiSim is HAMi serving one vendor's cards, in the shapes HAMi and the
// vendor's device plugin write (cited per case below): the node's
// registration and resource, hami-scheduler with the vendor's card-name
// annotations, the allocation annotation and the kubelet's device IDs, and
// which card's device nodes the plugin actually hands a container.
type hamiSim struct {
	r        *rig
	mu       *sync.Mutex
	key, reg string // the node's registration annotation and its value
	resource string
	shares   int // per card, as the node advertises resource
	allocKey string
	typeWord string
	cards    []simCard
	// pins are the annotations HAMi reads a card name from; ignorePins is
	// HAMi before v2.10 for Kunlunxin, which reads none of them.
	pins       []string
	ignorePins bool
	// cores is the compute field HAMi writes for a whole-card request with
	// these limits.
	cores func(limits map[string]string, c simCard) int
	// kubeletID is the kubelet's device ID for share n of card c.
	kubeletID func(c simCard, n int) string
	// phys is the node card number whose device nodes the plugin hands out
	// for each HAMi card; nil is the node's own numbering (card i is i).
	phys map[string]int
	// checked counts the hold pods whose device nodes were read.
	checked int
}

type simCard struct {
	id      string
	devmem  int
	devcore int
}

func (s *hamiSim) install(t *testing.T) {
	t.Helper()
	r := s.r
	n := strconv.Itoa(len(s.cards) * s.shares)
	r.srv.SetCapacity(testNode, s.resource, n, n)
	r.srv.SetNodeAnnotation(testNode, s.key, s.reg)
	r.srv.SetNodeLabel(testNode, labelHostname, testNode)
	base := r.srv.Kubelet
	r.srv.Kubelet = func(p *kubeapi.Pod) {
		if p.Spec.SchedulerName == DefaultHAMiScheduler {
			s.admit(p)
			return
		}
		base(p)
	}
	r.d.cards.holdCards = s.holdCards
	r.d.cards.podsTTL, r.d.cards.scheduleWait = 0, 300*time.Millisecond
}

func (s *hamiSim) admit(p *kubeapi.Pod) {
	s.mu.Lock()
	defer s.mu.Unlock()
	limits := p.Spec.Containers[0].Resources.Limits
	if limits[s.resource] == "" {
		p.Status.Phase = "Pending"
		return
	}
	used := map[string]bool{}
	for _, pod := range s.r.srv.Pods() {
		devs, _ := parseHAMiAllocated(pod.Metadata.Annotations[s.allocKey])
		for _, d := range devs {
			used[d.uuid] = true
		}
	}
	want := ""
	if !s.ignorePins {
		for _, pin := range s.pins {
			if v := p.Metadata.Annotations[pin]; v != "" {
				want = v
			}
		}
	}
	var card *simCard
	for i := range s.cards {
		c := &s.cards[i]
		if (want == "" || c.id == want) && !used[c.id] {
			card = c
			break
		}
	}
	if card == nil {
		unschedulable(p, "0/1 nodes are available: 1 1/1 CardUuidMismatch.")
		return
	}
	if p.Metadata.Annotations == nil {
		p.Metadata.Annotations = map[string]string{}
	}
	p.Metadata.Annotations[hamiBindPhase] = "success"
	p.Metadata.Annotations[s.allocKey] = fmt.Sprintf("%s,%s,%d,%d:;", card.id, s.typeWord, card.devmem, s.cores(limits, *card))
	p.Spec.NodeName = testNode
	kubefake.Running(p)
	s.r.kubelet.allocate(p.Metadata.Namespace, p.Metadata.Name, s.resource, []string{s.kubeletID(*card, 0)})
}

func (s *hamiSim) holdCards(_ context.Context, pod kubeapi.Pod) (map[int]bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.checked++
	live := s.r.srv.Pod(pod.Metadata.Namespace, pod.Metadata.Name)
	devs, _ := parseHAMiAllocated(live.Metadata.Annotations[s.allocKey])
	out := map[int]bool{}
	for _, d := range devs {
		for i, c := range s.cards {
			if c.id != d.uuid {
				continue
			}
			if n, ok := s.phys[c.id]; ok {
				out[n] = true
			} else {
				out[i] = true
			}
		}
	}
	return out, nil
}

func coresAsked(name string, dflt int) func(map[string]string, simCard) int {
	return func(limits map[string]string, _ simCard) int {
		if v := limits[name]; v != "" {
			n, _ := strconv.Atoi(v)
			return n
		}
		return dflt
	}
}

// hamiVendorCase is one vendor and version of HAMi, and what the platform
// should ask of it.
type hamiVendorCase struct {
	name    string
	ours    map[int]string // the node's probe
	bdfs    map[int]string // the node's cards' PCI addresses, when matched by them
	sim     hamiSim
	limits  map[string]string // the hold pod's, for card 1
	pinned  map[string]string // the hold pod's annotations, for card 1
	checked int               // hold pods whose device nodes are read
}

func hamiVendorCases() []hamiVendorCase {
	hygonOurs := map[int]string{0: "GPU-7d1e0c2a", 1: "GPU-7d1e0c2b", 2: "GPU-7d1e0c2c"}
	ascendOurs := map[int]string{0: "ascend-0", 1: "ascend-1", 2: "ascend-2"}
	hygonFake := func(c simCard, n int) string { return c.id + "-fake-" + strconv.Itoa(n) }
	dash := func(c simCard, n int) string { return c.id + "-" + strconv.Itoa(n) }
	return []hamiVendorCase{{
		// dcu-vgpu-device-plugin v1.0.5-v1.0.6 (internal/pkg/dcu/register.go:38),
		// seven-field records, HAMi up to v2.10 (pkg/device/hygon/device.go:39-48):
		// the cards are "DCU-<index>" and a request's compute defaults to 100.
		name: "Hygon, HAMi v2.10 with dcu-vgpu-device-plugin v1.0.6",
		ours: hygonOurs,
		sim: hamiSim{
			key:      "hami.io/node-dcu-register",
			reg:      "DCU-0,4,65520,100,K100_AI,0,true:DCU-1,4,65520,100,K100_AI,0,true:DCU-2,4,65520,100,K100_AI,0,true:",
			resource: "hygon.com/dcunum", shares: 4, allocKey: "hami.io/dcu-devices-allocated", typeWord: "DCU",
			cards:     []simCard{{"DCU-0", 65520, 100}, {"DCU-1", 65520, 100}, {"DCU-2", 65520, 100}},
			pins:      []string{"hygon.com/use-gpuuuid"},
			cores:     coresAsked("hygon.com/dcucores", 100),
			kubeletID: hygonFake,
		},
		limits:  map[string]string{"hygon.com/dcunum": "1", "hygon.com/dcucores": "100"},
		pinned:  map[string]string{"hygon.com/use-gpuuuid": "DCU-1"},
		checked: 1,
	}, {
		// dcu-vgpu-device-plugin master (internal/pkg/dcu/register.go:42-54,
		// util.go:143-151): nine-field records naming cards by serial number,
		// with the card's index.
		name: "Hygon, dcu-vgpu-device-plugin master with serial numbers",
		ours: hygonOurs,
		sim: hamiSim{
			key: "hami.io/node-dcu-register",
			reg: "DCU-TRYU380021080901,4,65520,100,DCU-K100_AI,0,true,0,hami:" +
				"DCU-TRYU380021080902,4,65520,100,DCU-K100_AI,0,true,1,hami:" +
				"DCU-TRYU380021080903,4,65520,100,DCU-K100_AI,0,true,2,hami:",
			resource: "hygon.com/dcunum", shares: 4, allocKey: "hami.io/dcu-devices-allocated", typeWord: "DCU",
			cards: []simCard{{"DCU-TRYU380021080901", 65520, 100}, {"DCU-TRYU380021080902", 65520, 100},
				{"DCU-TRYU380021080903", 65520, 100}},
			pins:      []string{"hygon.com/use-gpuuuid"},
			cores:     coresAsked("hygon.com/dcucores", 100),
			kubeletID: hygonFake,
		},
		limits:  map[string]string{"hygon.com/dcunum": "1", "hygon.com/dcucores": "100"},
		pinned:  map[string]string{"hygon.com/use-gpuuuid": "DCU-TRYU380021080902"},
		checked: 1,
	}, {
		// HAMi v2.11 (pkg/device/hygon/device.go:109-143, 414) with
		// k8s-hcu-device-plugin (register.go:120-140): the prefix hcu names
		// everything, and a request's compute defaults to none.
		name: "Hygon, HAMi v2.11 with k8s-hcu-device-plugin",
		ours: hygonOurs,
		sim: hamiSim{
			key: "hami.io/node-hcu-register",
			reg: "HCU-SN0A01,4,65520,100,HCU-K100_AI,0,true,0,hami:HCU-SN0A02,4,65520,100,HCU-K100_AI,0,true,1,hami:" +
				"HCU-SN0A03,4,65520,100,HCU-K100_AI,0,true,2,hami:",
			resource: "hygon.com/hcunum", shares: 4, allocKey: "hami.io/hcu-devices-allocated", typeWord: "HCU",
			cards:     []simCard{{"HCU-SN0A01", 65520, 100}, {"HCU-SN0A02", 65520, 100}, {"HCU-SN0A03", 65520, 100}},
			pins:      []string{"hygon.com/use-gpuuuid"},
			cores:     coresAsked("hygon.com/hcucores", 0),
			kubeletID: hygonFake,
		},
		limits:  map[string]string{"hygon.com/hcunum": "1", "hygon.com/hcucores": "100"},
		pinned:  map[string]string{"hygon.com/use-gpuuuid": "HCU-SN0A02"},
		checked: 1,
	}, {
		// ascend-device-plugin v1.1.0 and later (internal/server/register.go:
		// 146-155, manager.go:285): JSON naming cards by die ID, the index left
		// out when 0; HAMi's keys from pkg/device/ascend/device.go:105-125.
		name: "Ascend, ascend-device-plugin v1.1.0 with die IDs",
		ours: ascendOurs,
		sim: hamiSim{
			key: "hami.io/node-register-Ascend910B3",
			reg: `[{"id":"0A1B2C3D-00000001-26249033-82528485-104301E3","count":4,"devmem":65536,"devcore":20,"type":"Ascend910B3","health":true},` +
				`{"id":"0A1B2C3D-00000002-26249033-82528485-104301E3","index":1,"count":4,"devmem":65536,"devcore":20,"type":"Ascend910B3","health":true},` +
				`{"id":"0A1B2C3D-00000003-26249033-82528485-104301E3","index":2,"count":4,"devmem":65536,"devcore":20,"type":"Ascend910B3","health":true}]`,
			resource: "huawei.com/Ascend910B3", shares: 4, allocKey: "hami.io/Ascend910B3-devices-allocated", typeWord: "Ascend910B3",
			cards: []simCard{{"0A1B2C3D-00000001-26249033-82528485-104301E3", 65536, 20},
				{"0A1B2C3D-00000002-26249033-82528485-104301E3", 65536, 20}, {"0A1B2C3D-00000003-26249033-82528485-104301E3", 65536, 20}},
			pins:      []string{"hami.io/use-Ascend910B3-uuid"},
			cores:     func(map[string]string, simCard) int { return 0 },
			kubeletID: dash,
		},
		limits:  map[string]string{"huawei.com/Ascend910B3": "1"},
		pinned:  map[string]string{"hami.io/use-Ascend910B3-uuid": "0A1B2C3D-00000002-26249033-82528485-104301E3"},
		checked: 1,
	}, {
		// ascend-device-plugin v1.0.1 (internal/manager/manager.go:127): the
		// cards are "<model>-<physical ID>", with no index.
		name: "Ascend, ascend-device-plugin v1.0.1 with model and physical ID",
		ours: ascendOurs,
		sim: hamiSim{
			key: "hami.io/node-register-Ascend910B3",
			reg: `[{"id":"Ascend910B3-0","count":4,"devmem":65536,"devcore":20,"type":"Ascend910B3","health":true},` +
				`{"id":"Ascend910B3-1","count":4,"devmem":65536,"devcore":20,"type":"Ascend910B3","health":true},` +
				`{"id":"Ascend910B3-2","count":4,"devmem":65536,"devcore":20,"type":"Ascend910B3","health":true}]`,
			resource: "huawei.com/Ascend910B3", shares: 4, allocKey: "hami.io/Ascend910B3-devices-allocated", typeWord: "Ascend910B3",
			cards:     []simCard{{"Ascend910B3-0", 65536, 20}, {"Ascend910B3-1", 65536, 20}, {"Ascend910B3-2", 65536, 20}},
			pins:      []string{"hami.io/use-Ascend910B3-uuid"},
			cores:     func(map[string]string, simCard) int { return 0 },
			kubeletID: dash,
		},
		limits:  map[string]string{"huawei.com/Ascend910B3": "1"},
		pinned:  map[string]string{"hami.io/use-Ascend910B3-uuid": "Ascend910B3-1"},
		checked: 1,
	}, {
		// Kunlunxin vXPU (pkg/device/kunlun/vdevice.go:34-71). HAMi's docs
		// call the card name a bus ID and the device plugin is closed source;
		// HAMi's own allocation annotation splits devices on ':', so the name
		// cannot be a PCI address as written. Opaque names stand for it, and
		// the card is matched by its registered index. The shares per card are
		// not in HAMi's source; 4 stands for them.
		name: "Kunlunxin vXPU, cards matched by registered index",
		ours: map[int]string{0: "xpu-0", 1: "xpu-1", 2: "xpu-2"},
		sim: hamiSim{
			key: "hami.io/node-register-xpu",
			reg: `[{"id":"XPU-3b00","count":4,"devmem":98304,"devcore":100,"type":"XPU","health":true},` +
				`{"id":"XPU-5e00","index":1,"count":4,"devmem":98304,"devcore":100,"type":"XPU","health":true},` +
				`{"id":"XPU-8600","index":2,"count":4,"devmem":98304,"devcore":100,"type":"XPU","health":true}]`,
			resource: "kunlunxin.com/vxpu", shares: 4, allocKey: "hami.io/xpu-devices-allocated", typeWord: "XPU",
			cards:     []simCard{{"XPU-3b00", 98304, 100}, {"XPU-5e00", 98304, 100}, {"XPU-8600", 98304, 100}},
			pins:      []string{"hami.io/use-xpu-uuid", "baidu.com/use-gpuuuid"},
			cores:     func(map[string]string, simCard) int { return 100 },
			kubeletID: dash,
		},
		limits:  map[string]string{"kunlunxin.com/vxpu": "1"},
		pinned:  map[string]string{"hami.io/use-xpu-uuid": "XPU-5e00", "baidu.com/use-gpuuuid": "XPU-5e00"},
		checked: 1,
	}, {
		// HAMi v2.10 and later with amd-device-plugin (plugin.go:676-733,
		// pkg/device/amd/device.go:528-570): cards named by AMD SMI UUID, ten
		// shares each, and a whole card's compute is all its compute units.
		// The kubelet's device IDs are "<PCI address>#<share>"
		// (plugin.go:527-537).
		name: "AMD, HAMi v2.10 with amd-device-plugin",
		ours: map[int]string{0: "amd-0000:43:00.0", 1: "amd-0000:c3:00.0", 2: "amd-0000:e3:00.0"},
		bdfs: map[int]string{0: "0000:43:00.0", 1: "0000:c3:00.0", 2: "0000:e3:00.0"},
		sim: hamiSim{
			key: "hami.io/node-amd-register",
			reg: `[{"id":"5c8a1f00d7e3b001","count":10,"devmem":196592,"devcore":304,"type":"AMD Instinct MI300X","health":true},` +
				`{"id":"5c8a1f00d7e3b002","index":1,"count":10,"devmem":196592,"devcore":304,"type":"AMD Instinct MI300X","health":true},` +
				`{"id":"5c8a1f00d7e3b003","index":2,"count":10,"devmem":196592,"devcore":304,"type":"AMD Instinct MI300X","health":true}]`,
			resource: "amd.com/gpu", shares: 10, allocKey: "hami.io/amd-devices-allocated", typeWord: "AMD Instinct MI300X",
			cards: []simCard{{"5c8a1f00d7e3b001", 196592, 304}, {"5c8a1f00d7e3b002", 196592, 304}, {"5c8a1f00d7e3b003", 196592, 304}},
			pins:  []string{"amd.com/use-gpu-uuid"},
			cores: func(_ map[string]string, c simCard) int { return c.devcore },
			kubeletID: func(c simCard, n int) string {
				bdf := map[string]string{"5c8a1f00d7e3b001": "0000:43:00.0", "5c8a1f00d7e3b002": "0000:c3:00.0", "5c8a1f00d7e3b003": "0000:e3:00.0"}[c.id]
				return bdf + "#" + strconv.Itoa(n)
			},
		},
		limits:  map[string]string{"amd.com/gpu": "1"},
		pinned:  map[string]string{"amd.com/use-gpu-uuid": "5c8a1f00d7e3b002"},
		checked: 1,
	}}
}

func newHAMiVendorRig(t *testing.T, c hamiVendorCase) (*rig, *hamiSim) {
	t.Helper()
	r := newRigFor(t, c.sim.resource, c.ours, nil)
	if c.bdfs != nil {
		r.d.cards.cardBDFs = func(context.Context) (map[int]string, error) { return c.bdfs, nil }
	}
	s := c.sim
	s.r, s.mu = r, &sync.Mutex{}
	s.install(t)
	return r, &s
}

// Each vendor's card 1 is borrowed through HAMi by HAMi's name for it, with
// the vendor's request for a whole card, and held as the node's card 1. A
// card matched by number is checked against the device nodes its hold pod
// got; one matched by UUID or PCI address is not.
func TestHAMiVendorsBorrowTheWantedCardWhole(t *testing.T) {
	for _, c := range hamiVendorCases() {
		t.Run(c.name, func(t *testing.T) {
			r, s := newHAMiVendorRig(t, c)
			v, err := r.d.cards.refresh(context.Background())
			if err != nil || v.mode != modeHAMi || v.resource != c.sim.resource {
				t.Fatalf("view = mode %v resource %q shared %q, %v", v.mode, v.resource, v.shared, err)
			}
			if _, err := r.d.Run(context.Background(), spec("gpuworks-aaaaaaaaaaaa", 1)); err != nil {
				t.Fatal(err)
			}
			var hold *kubeapi.Pod
			for _, p := range r.srv.Pods() {
				if strings.HasPrefix(p.Metadata.Name, holdPrefix) {
					if hold != nil {
						t.Fatalf("more than one hold pod")
					}
					hold = &p
				}
			}
			if hold == nil {
				t.Fatal("no hold pod")
			}
			if hold.Spec.SchedulerName != DefaultHAMiScheduler || hold.Spec.NodeSelector[labelHostname] != testNode {
				t.Fatalf("hold pod scheduler %q selector %v", hold.Spec.SchedulerName, hold.Spec.NodeSelector)
			}
			if got := hold.Spec.Containers[0].Resources.Limits; !maps.Equal(got, c.limits) {
				t.Fatalf("limits = %v, want %v", got, c.limits)
			}
			if !containsAll(hold.Metadata.Annotations, c.pinned) {
				t.Fatalf("annotations = %v, want %v", hold.Metadata.Annotations, c.pinned)
			}
			if r.d.cards.held[c.ours[1]] != hold.Metadata.Name || len(r.d.cards.held) != 1 {
				t.Fatalf("held = %v, want card %s", r.d.cards.held, c.ours[1])
			}
			if s.checked != c.checked {
				t.Fatalf("device checks = %d, want %d", s.checked, c.checked)
			}
		})
	}
}

func containsAll(got, want map[string]string) bool {
	for k, v := range want {
		if got[k] != v {
			return false
		}
	}
	return true
}

// Where HAMi's device plugin numbers the cards otherwise than the node's
// probe, the hold pod gets another card's device nodes: the card is not
// taken, the hold pod is deleted, and the reason names both cards.
func TestHAMiHoldPodWithAnotherCardsDevicesIsNotKept(t *testing.T) {
	c := hamiVendorCases()[0] // Hygon, DCU-<index>
	c.sim.phys = map[string]int{"DCU-0": 0, "DCU-1": 2, "DCU-2": 1}
	r, _ := newHAMiVendorRig(t, c)
	_, err := r.d.Run(context.Background(), spec("gpuworks-aaaaaaaaaaaa", 1))
	if err == nil || !strings.Contains(err.Error(), "HAMi's card DCU-1 should be the node's card 1, but the hold pod got the device nodes of card 2") {
		t.Fatalf("Run = %v", err)
	}
	if len(r.d.cards.held) != 0 {
		t.Fatalf("held = %v", r.d.cards.held)
	}
	if holds := r.holdPods(); len(holds) != 0 {
		t.Fatalf("hold pods left = %v", holds)
	}
}

// A HAMi before v2.10 ignores Kunlunxin card names and may give another
// card; the allocation check catches it before any device is read.
func TestHAMiThatIgnoresTheCardNameGivesNothing(t *testing.T) {
	c := hamiVendorCases()[5] // Kunlunxin vXPU
	c.sim.ignorePins = true
	r, _ := newHAMiVendorRig(t, c)
	_, err := r.d.Run(context.Background(), spec("gpuworks-aaaaaaaaaaaa", 1))
	if err == nil || !strings.Contains(err.Error(), "HAMi gave the hold pod XPU-3b00 instead of card XPU-5e00") {
		t.Fatalf("Run = %v", err)
	}
	if len(r.d.cards.held) != 0 {
		t.Fatalf("held = %v", r.d.cards.held)
	}
}

// What HAMi serves in a way the platform cannot borrow from leaves the
// node's cards reported as not the platform's, with the reason.
func TestHAMiVendorRegistrationsThePlatformDoesNotBorrowThrough(t *testing.T) {
	cases := hamiVendorCases()
	ascend := cases[3]
	for _, tc := range []struct {
		name string
		c    hamiVendorCase
		edit func(r *rig, s *hamiSim)
		want string
	}{{
		name: "Ascend 910C super pod",
		c:    ascend,
		edit: func(r *rig, s *hamiSim) {
			r.srv.UpdateNode(testNode, func(n *kubeapi.Node) {
				delete(n.Metadata.Annotations, s.key)
				n.Metadata.Annotations["hami.io/node-register-Ascend910C"] = strings.ReplaceAll(s.reg, "Ascend910B3", "Ascend910C")
				n.Status.Capacity["huawei.com/Ascend910C"] = "12"
			})
		},
		want: "HAMi serves Ascend910C cards as pairs of dies",
	}, {
		name: "Ascend in ENPU mode only",
		c:    ascend,
		edit: func(r *rig, _ *hamiSim) {
			r.srv.SetNodeAnnotation(testNode, "hami.io/enpu", "true")
			r.srv.SetNodeAnnotation(testNode, "hami-vnpu-core", "false")
		},
		want: "ENPU mode only",
	}, {
		// Another plugin's vNPU templates of the same model are partitions,
		// not HAMi's own memory and compute resources.
		name: "Ascend vNPU templates beside HAMi's registration",
		c:    ascend,
		edit: func(r *rig, _ *hamiSim) {
			r.srv.SetCapacity(testNode, "huawei.com/Ascend910B3-4c", "2", "2")
		},
		want: "huawei.com/Ascend910B3-4c",
	}, {
		name: "AMD compute partitions",
		c:    cases[6],
		edit: func(r *rig, s *hamiSim) {
			r.srv.SetNodeAnnotation(testNode, s.key, strings.Replace(s.reg, `"health":true}`, `"health":true,"mode":"cpx"}`, 1))
		},
		want: "as a cpx compute partition",
	}, {
		name: "Hygon plugin registering fewer shares than it serves",
		c:    cases[2],
		edit: func(r *rig, s *hamiSim) {
			r.srv.SetNodeAnnotation(testNode, s.key, strings.Replace(s.reg, "HCU-SN0A01,4,", "HCU-SN0A01,3,", 1))
		},
		want: "HAMi registered 11 shares of 3 cards on this node but the node advertises hygon.com/hcunum 12",
	}, {
		name: "two of HAMi's cards with one number",
		c:    cases[0],
		edit: func(r *rig, s *hamiSim) {
			r.srv.SetNodeAnnotation(testNode, s.key, "DCU-0,4,65520,100,K100_AI,0,true:DCU-00,4,65520,100,K100_AI,0,true:DCU-1,4,65520,100,K100_AI,0,true:")
		},
		want: "which match neither the node's card UUIDs nor one number each",
	}, {
		name: "a card number the node's probe does not list",
		c:    cases[0],
		edit: func(r *rig, s *hamiSim) {
			r.srv.SetNodeAnnotation(testNode, s.key, "DCU-0,4,65520,100,K100_AI,0,true:DCU-1,4,65520,100,K100_AI,0,true:DCU-7,4,65520,100,K100_AI,0,true:")
		},
		want: "HAMi's card DCU-7 is number 7, which the node's probe does not list",
	}, {
		name: "a vendor HAMi serves that the platform does not borrow from",
		c:    cases[0],
		edit: func(r *rig, s *hamiSim) {
			r.srv.UpdateNode(testNode, func(n *kubeapi.Node) {
				delete(n.Metadata.Annotations, s.key)
				n.Metadata.Annotations["hami.io/node-tecorigin-register"] = "SN1,4,15296,15,Tecorigin,0,true,0,hami-core:"
			})
		},
		want: "HAMi manages cards on this node (hami.io/node-tecorigin-register) that the platform cannot borrow through it",
	}, {
		// A word with "cu" in it is Hygon's only where the node advertises
		// the resource it would name.
		name: "a cu word without its Hygon resource",
		c:    cases[0],
		edit: func(r *rig, s *hamiSim) {
			r.srv.UpdateNode(testNode, func(n *kubeapi.Node) {
				delete(n.Metadata.Annotations, s.key)
				n.Metadata.Annotations["hami.io/node-gcu-register"] = s.reg
			})
		},
		want: "HAMi manages cards on this node (hami.io/node-gcu-register)",
	}} {
		t.Run(tc.name, func(t *testing.T) {
			r, s := newHAMiVendorRig(t, tc.c)
			tc.edit(r, s)
			v, err := r.d.cards.refresh(context.Background())
			if err != nil || v.mode != modeFractional || !strings.Contains(v.shared, tc.want) {
				t.Fatalf("view = mode %v shared %q, %v; want %q", v.mode, v.shared, err, tc.want)
			}
			holders, err := r.d.cards.holders(context.Background())
			if err != nil || len(holders) != len(tc.c.ours) {
				t.Fatalf("holders = %v, %v: every card is reported", holders, err)
			}
		})
	}
}

// HAMi's admission claims a resource whose cards HAMi registers nowhere
// (Kunlunxin whole XPUs): with no registration the platform cannot tell HAMi
// serves the node, borrows as from a plain device plugin, and the node-bound
// hold pod is refused. The borrow fails with the webhook's own answer and
// leaves no hold pod behind. (The answer is not read: error text is only
// classified in the adapters listed under error_text_classification.)
func TestHAMiAdmissionWithoutRegistrationFailsTheBorrowWithItsAnswer(t *testing.T) {
	cards := map[int]string{0: "xpu-0", 1: "xpu-1"}
	r := newRigFor(t, "kunlunxin.com/xpu", cards, []string{"xpu-dev-0", "xpu-dev-1"})
	r.srv.SetCapacity(testNode, "kunlunxin.com/xpu", "2", "2")
	// HAMi's webhook (pkg/scheduler/webhook.go:88-93) refuses a pod that asks
	// for a resource it serves and already names its node.
	r.srv.Admission = func(p *kubeapi.Pod) (string, string) {
		if _, ok := p.Spec.Containers[0].Resources.Limits["kunlunxin.com/xpu"]; ok && p.Spec.NodeName != "" {
			return "vgpu.hami.io", "pod has node assigned"
		}
		return "", ""
	}
	_, err := r.d.Run(context.Background(), spec("gpuworks-aaaaaaaaaaaa", 1))
	if err == nil || !strings.Contains(err.Error(), "pod has node assigned") {
		t.Fatalf("Run = %v, want the webhook's answer", err)
	}
	if holds := r.holdPods(); len(holds) != 0 {
		t.Fatalf("hold pods left behind: %v", holds)
	}
}
