package kube

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"strings"
	"testing"
	"time"

	"gpuworks.ai/gpuworks/internal/agent/runtime/kube/kubeapi"
)

func TestHAMiRegistrationKeysAndVendors(t *testing.T) {
	node := kubeapi.Node{Metadata: kubeapi.ObjectMeta{Annotations: map[string]string{
		"hami.io/node-nvidia-register":        "x",
		"hami.io/node-register-Ascend910B4-1": "x",
		"hami.io/node-register-xpu":           "x",
		"hami.io/node-handshake-dcu":          "x", // a handshake, not a registration
		"hami.io/node-nvidia-score":           "x",
	}}}
	var got []string
	for _, r := range hamiRegistrations(node) {
		got = append(got, r.key+"="+r.word)
	}
	want := []string{"hami.io/node-nvidia-register=nvidia", "hami.io/node-register-Ascend910B4-1=Ascend910B4-1", "hami.io/node-register-xpu=xpu"}
	if strings.Join(got, " ") != strings.Join(want, " ") {
		t.Fatalf("registrations = %v, want %v", got, want)
	}
	capacity := map[string]string{"hygon.com/dcunum": "8"}
	for word, want := range map[string]*hamiVendor{
		"nvidia": hamiNVIDIA, "amd": hamiAMD, "xpu": hamiKunlunVXPU, "Ascend910B4-1": hamiAscend, "Ascend310P": hamiAscend,
		"dcu": hamiHygon, "hcu": nil, "gcu": nil, "biren": nil, "MR-V100": nil,
	} {
		if got := hamiVendorOf(word, capacity); got != want {
			t.Errorf("vendor of %q = %v, want %v", word, got, want)
		}
	}
	// Ascend's hold pod names the card by the registration's word, which
	// is also its resource's name.
	if got := hamiAscend.pins("Ascend910B4-1"); len(got) != 1 || got[0] != "hami.io/use-Ascend910B4-1-uuid" {
		t.Fatalf("Ascend pins = %v", got)
	}
}

// The kubelet's device IDs of HAMi's plugins map to the card HAMi names,
// never to the share number they end in.
func TestCardOfHAMiDevice(t *testing.T) {
	p := &cardPool{
		cards: func(context.Context) (map[int]string, error) {
			return map[int]string{0: "GPU-a", 1: "GPU-b", 2: "GPU-c"}, nil
		},
		cardBDFs: func(context.Context) (map[int]string, error) {
			return map[int]string{0: "0000:43:00.0", 1: "0000:63:00.0", 2: "0000:83:00.0"}, nil
		},
	}
	h := &hamiNode{byID: map[string]string{"DCU-1": "GPU-b", "0A1B2C3D-00000003": "GPU-c", "GPU-a": "GPU-a"}}
	for device, want := range map[string]string{
		"DCU-1-fake-3":        "GPU-b",
		"0A1B2C3D-00000003-0": "GPU-c",
		"GPU-a-9":             "GPU-a",
		"0000:63:00.0#4":      "GPU-b",
		"DCU-5-fake-1":        "",
	} {
		if got := p.cardOfHAMiDevice(context.Background(), h, device); got != want {
			t.Errorf("card of %q = %q, want %q", device, got, want)
		}
	}
}

// The hold pod's container lists its character devices' numbers; those of a
// card's own device nodes on the host name the card, and the nodes every
// card shares name none. /dev/null and /dev/zero stand in for two cards'
// nodes and /dev/full for a shared one: real character devices whose
// numbers are fixed (1:3, 1:5, 1:7).
func TestHoldCardIndexesReadTheContainersDeviceNumbers(t *testing.T) {
	for _, path := range []string{"/dev/null", "/dev/zero", "/dev/full"} {
		if _, err := statDeviceNumber(path); err != nil {
			t.Skipf("no %s on this host: %v", path, err)
		}
	}
	images := &fakeImages{execOut: []byte("1:5\n1:7\n88:0\n")}
	d := New(Options{Images: images, Log: slog.New(slog.DiscardHandler),
		CardDevices: func(context.Context) (map[int][]string, error) {
			return map[int][]string{0: {"/dev/null", "/dev/full"}, 1: {"/dev/zero", "/dev/full"}}, nil
		}})
	pod := kubeapi.Pod{Metadata: kubeapi.ObjectMeta{Name: "gpuworks-hold-x"}}
	pod.Status.ContainerStatuses = []kubeapi.ContainerStatus{{Name: "hold", ContainerID: "containerd://c0ffee"}}
	got, err := d.holdCardIndexes(context.Background(), pod)
	if err != nil || !maps.Equal(got, map[int]bool{1: true}) {
		t.Fatalf("cards = %v, %v; want card 1 only", got, err)
	}
	if len(images.execs) != 1 || images.execs[0][0] != "c0ffee" || images.execs[0][1] != "sh" {
		t.Fatalf("execs = %v", images.execs)
	}
	// A pod with no container yet cannot be read.
	if _, err := d.holdCardIndexes(context.Background(), kubeapi.Pod{}); err == nil {
		t.Fatal("a pod without a container was read")
	}
}

// How HAMi's card names map to the node's cards, by the shape of the
// registration: by UUID or PCI address exactly; by registered number only
// where the registration numbers its cards (a seven-field record does not,
// and JSON leaves out a 0); by the name's -<n> otherwise; and a node with one
// card each side exactly. NVIDIA's names are the probe's UUIDs, so its cards
// are matched by name only. Sick cards are named for their holders but never
// offered.
func TestMapHAMiCards(t *testing.T) {
	ours := map[int]string{0: "GPU-a", 1: "GPU-b", 2: "GPU-c"}
	bdfs := map[int]string{0: "0000:43:00.0", 1: "0000:63:00.0", 2: "0000:83:00.0"}
	type card struct {
		id    string
		index int
		exact bool
	}
	for _, tc := range []struct {
		name   string
		hv     *hamiVendor // hamiHygon when nil
		ours   map[int]string
		reg    string
		cards  map[string]card
		byID   map[string]string
		refuse string
	}{{
		name:  "UUIDs",
		hv:    hamiNVIDIA,
		reg:   "GPU-a,10,46068,100,NVIDIA,0,true:GPU-b,10,46068,100,NVIDIA,0,false:",
		cards: map[string]card{"GPU-a": {"GPU-a", 0, true}},
		byID:  map[string]string{"GPU-a": "GPU-a", "GPU-b": "GPU-b"},
	}, {
		// A card the probe does not list is no card of the platform's, even
		// where its UUID ends in what reads as a number or the registration
		// numbers it.
		name: "NVIDIA UUIDs the probe does not list",
		hv:   hamiNVIDIA,
		reg: `[{"id":"GPU-a","count":10,"devmem":46068,"health":true},` +
			`{"id":"GPU-5b6f0c2a-1e2d-4c3b-8a9f-000000000002","index":2,"count":10,"devmem":46068,"health":true},` +
			`{"id":"GPU-5b6f0c2a-1e2d-4c3b-8a9f-000000000001","index":1,"count":10,"devmem":46068,"health":false}]`,
		cards: map[string]card{"GPU-a": {"GPU-a", 0, true}},
		byID:  map[string]string{"GPU-a": "GPU-a"},
	}, {
		name:  "PCI addresses",
		reg:   `[{"id":"0000:63:00.0","count":4,"devmem":98304,"health":true}]`,
		cards: map[string]card{"GPU-b": {"0000:63:00.0", 1, true}},
		byID:  map[string]string{"0000:63:00.0": "GPU-b"},
	}, {
		// dcu-vgpu-device-plugin v1.0.6: seven fields, no number; with card
		// 0 sick, DCU-1 is still card 1, not the missing number's 0.
		name:  "seven fields with the first card sick",
		reg:   "DCU-0,4,65520,100,K100_AI,0,false:DCU-1,4,65520,100,K100_AI,0,true:DCU-2,4,65520,100,K100_AI,0,true:",
		cards: map[string]card{"GPU-b": {"DCU-1", 1, false}, "GPU-c": {"DCU-2", 2, false}},
		byID:  map[string]string{"DCU-0": "GPU-a", "DCU-1": "GPU-b", "DCU-2": "GPU-c"},
	}, {
		// JSON leaves out index 0, which is then card 0.
		name: "JSON numbers",
		reg: `[{"id":"die-x","count":4,"devmem":65536,"health":true},` +
			`{"id":"die-y","index":2,"count":4,"devmem":65536,"health":true},{"id":"die-z","index":1,"count":4,"devmem":65536,"health":false}]`,
		cards: map[string]card{"GPU-a": {"die-x", 0, false}, "GPU-c": {"die-y", 2, false}},
		byID:  map[string]string{"die-x": "GPU-a", "die-y": "GPU-c", "die-z": "GPU-b"},
	}, {
		name:  "one card each side",
		ours:  map[int]string{0: "GPU-a"},
		reg:   `[{"id":"5c8a1f00d7e3b001","count":10,"devmem":196592,"devcore":304,"health":true}]`,
		cards: map[string]card{"GPU-a": {"5c8a1f00d7e3b001", 0, true}},
		byID:  map[string]string{"5c8a1f00d7e3b001": "GPU-a"},
	}, {
		name:   "two names without a number",
		reg:    `[{"id":"die-x","count":4,"devmem":65536,"health":true},{"id":"die-y","count":4,"devmem":65536,"health":true}]`,
		refuse: "HAMi names this node's cards die-x, die-y, which match neither the node's card UUIDs nor one number each",
	}, {
		name:   "a number the probe does not list",
		reg:    "DCU-0,4,65520,100,K100_AI,0,true:DCU-7,4,65520,100,K100_AI,0,true:",
		refuse: "HAMi's card DCU-7 is number 7, which the node's probe does not list",
	}, {
		name:   "a number and a UUID for the same card",
		reg:    `[{"id":"GPU-b","count":4,"devmem":65536,"health":true},{"id":"die-y","index":1,"count":4,"devmem":65536,"health":true}]`,
		refuse: "HAMi's cards GPU-b and die-y both match the node's card 1",
	}} {
		t.Run(tc.name, func(t *testing.T) {
			byIndex := ours
			if tc.ours != nil {
				byIndex = tc.ours
			}
			p := &cardPool{cardBDFs: func(context.Context) (map[int]string, error) { return bdfs, nil }}
			entries, err := parseHAMiRegistration(tc.reg)
			if err != nil {
				t.Fatal(err)
			}
			hv := tc.hv
			if hv == nil {
				hv = hamiHygon
			}
			cards, byID, refusal := p.mapHAMiCards(context.Background(), hv, entries, byIndex)
			if refusal != tc.refuse {
				t.Fatalf("refusal = %q, want %q", refusal, tc.refuse)
			}
			got := map[string]card{}
			for uuid, c := range cards {
				got[uuid] = card{c.id, c.index, c.exact}
			}
			if tc.refuse == "" && (!maps.Equal(got, tc.cards) || !maps.Equal(byID, tc.byID)) {
				t.Fatalf("cards = %v, byID = %v; want %v, %v", got, byID, tc.cards, tc.byID)
			}
		})
	}
}

// A hold pod's signature is what it was created for. The API server names
// the default scheduler on every pod that names none, which is no sign of
// HAMi; through HAMi's scheduler the card is what HAMi counts cards by, even
// where the classifier calls that resource a share.
func TestHoldSignature(t *testing.T) {
	pod := func(scheduler string, limits map[string]string) kubeapi.Pod {
		var p kubeapi.Pod
		p.Spec.SchedulerName = scheduler
		p.Spec.Containers = []kubeapi.Container{{Resources: &kubeapi.Resources{Limits: limits}}}
		return p
	}
	for _, tc := range []struct {
		pod  kubeapi.Pod
		want string
	}{
		{pod("", map[string]string{"nvidia.com/gpu": "1"}), "plugin:nvidia.com/gpu"},
		{pod(kubeapi.DefaultSchedulerName, map[string]string{"nvidia.com/gpu": "1"}), "plugin:nvidia.com/gpu"},
		{pod("hami-scheduler", map[string]string{"nvidia.com/gpu": "1", "nvidia.com/gpucores": "100"}), "hami:nvidia.com/gpu"},
		{pod("hami-scheduler", map[string]string{"hygon.com/dcunum": "1", "hygon.com/dcucores": "100"}), "hami:hygon.com/dcunum"},
		{pod("hami-scheduler", map[string]string{"hygon.com/hcunum": "1", "hygon.com/hcucores": "100"}), "hami:hygon.com/hcunum"},
		{pod("hami-scheduler", map[string]string{"kunlunxin.com/vxpu": "1"}), "hami:kunlunxin.com/vxpu"},
		{pod("hami-scheduler", map[string]string{"huawei.com/Ascend910B3": "1"}), "hami:huawei.com/Ascend910B3"},
		{pod("hami-scheduler", map[string]string{"amd.com/gpu": "1"}), "hami:amd.com/gpu"},
		{pod(kubeapi.DefaultSchedulerName, map[string]string{resACKMem: "48"}), "ack-gpushare"},
	} {
		if got := holdSignature(tc.pod); got != tc.want {
			t.Errorf("signature of %q %v = %q, want %q", tc.pod.Spec.SchedulerName, tc.pod.Spec.Containers[0].Resources.Limits, got, tc.want)
		}
	}
}

// A card matched by number is kept only when its hold pod's container is
// read to hold that card's device nodes and no other card's.
func TestCheckHoldCard(t *testing.T) {
	want := hamiCard{id: "DCU-1", index: 1}
	for name, tc := range map[string]struct {
		read    func(context.Context, kubeapi.Pod) (map[int]bool, error)
		wantErr string
	}{
		"cannot read":   {nil, "the platform cannot see which card's device nodes the hold pod got"},
		"read fails":    {func(context.Context, kubeapi.Pod) (map[int]bool, error) { return nil, errors.New("exec refused") }, "cannot read which card's device nodes the hold pod got: exec refused"},
		"no card":       {func(context.Context, kubeapi.Pod) (map[int]bool, error) { return map[int]bool{}, nil }, "got the device nodes of no card"},
		"another card":  {func(context.Context, kubeapi.Pod) (map[int]bool, error) { return map[int]bool{2: true}, nil }, "got the device nodes of card 2; HAMi's device plugin numbers the cards differently"},
		"two cards":     {func(context.Context, kubeapi.Pod) (map[int]bool, error) { return map[int]bool{1: true, 2: true}, nil }, "got the device nodes of card 1, 2"},
		"the card only": {func(context.Context, kubeapi.Pod) (map[int]bool, error) { return map[int]bool{1: true}, nil }, ""},
	} {
		p := &cardPool{holdCards: tc.read, now: time.Now}
		err := p.checkHoldCard(context.Background(), kubeapi.Pod{}, want)
		if (tc.wantErr == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), tc.wantErr)) {
			t.Errorf("%s: err = %v, want %q", name, err, tc.wantErr)
		}
	}
}

// HAMi's own resources beside the card resource are the memory and compute
// ones it names after it; another plugin's partitions of the same cards are
// not.
func TestHAMiOwnResource(t *testing.T) {
	for _, tc := range []struct {
		resource, word, name string
		own                  bool
	}{
		{"huawei.com/Ascend910B3", "Ascend910B3", "huawei.com/Ascend910B3-memory", true},
		{"huawei.com/Ascend910B3", "Ascend910B3", "huawei.com/Ascend910B3-core", true},
		{"huawei.com/Ascend910B3", "Ascend910B3", "huawei.com/Ascend910B3-4c", false},
		{"huawei.com/Ascend310P", "Ascend310P", "huawei.com/Ascend310P-2c", false},
		{"kunlunxin.com/vxpu", "xpu", "kunlunxin.com/vxpu-memory", true},
		{"hygon.com/dcunum", "dcu", "hygon.com/dcumem", true},
		{"hygon.com/dcunum", "dcu", "hygon.com/dcucores", true},
		{"nvidia.com/gpu", "nvidia", "nvidia.com/gpumem-percentage", true},
		{"nvidia.com/gpu", "nvidia", "nvidia.com/mig-1g.10gb", false},
	} {
		if got := hamiOwnResource(tc.resource, tc.word, tc.name); got != tc.own {
			t.Errorf("hamiOwnResource(%q, %q, %q) = %v, want %v", tc.resource, tc.word, tc.name, got, tc.own)
		}
	}
}
