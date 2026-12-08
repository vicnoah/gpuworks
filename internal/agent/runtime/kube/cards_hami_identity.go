package kube

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/sys/unix"

	"gpuworks.ai/gpuworks/internal/agent/runtime/kube/kubeapi"
)

// Which of the platform's cards a HAMi card is.
//
// HAMi names a card the way its vendor's device plugin does: NVIDIA's by the
// UUID the platform also uses, the others by a die ID, a serial number, a
// PCI address or the card's number ("DCU-0", "Ascend910B3-0"). Where the
// name is the platform's own (a UUID or the PCI address), the card is known.
// Otherwise it is matched by the number HAMi registered for it, or the
// number its name ends in, and that is an assumption: that the plugin
// numbers cards as the platform's probe does. A borrowed card matched that
// way is checked once its hold pod runs, against the device nodes the
// pod's container actually got (holdCards); were the numbering to differ,
// HAMi's books would say card A while the platform's instance used card B,
// which HAMi would then give to someone else.

// mapHAMiCards matches the healthy cards of a registration to the node's
// cards, keyed by card UUID, and names every registered card it can, sick
// ones too (byID: HAMi's name to card UUID, for the pods still on them).
// refusal is why the healthy ones cannot be matched one to one, "" when they
// can. A vendor whose cards HAMi names by the probe's UUIDs is matched by
// name only: a healthy card the probe does not list is left out, as no
// card of the platform's.
func (p *cardPool) mapHAMiCards(ctx context.Context, hv *hamiVendor, entries []hamiRegistered, byIndex map[int]string) (cards map[string]hamiCard, byID map[string]string, refusal string) {
	indexOf := make(map[string]int, len(byIndex))
	for i, uuid := range byIndex {
		indexOf[uuid] = i
	}
	cards = map[string]hamiCard{}
	take := func(e hamiRegistered, index int, exact bool) string {
		uuid, ok := byIndex[index]
		if !ok {
			return fmt.Sprintf("HAMi's card %s is number %d, which the node's probe does not list", e.ID, index)
		}
		if prev, taken := cards[uuid]; taken {
			return fmt.Sprintf("HAMi's cards %s and %s both match the node's card %d", prev.id, e.ID, index)
		}
		cards[uuid] = hamiCard{id: e.ID, index: index, exact: exact, devmem: e.Devmem, devcore: e.Devcore, count: e.Count}
		return ""
	}
	// exactly is the node's card e names by UUID or PCI address.
	exactly := func(e hamiRegistered) (int, bool) {
		if i, ok := indexOf[e.ID]; ok {
			return i, true
		}
		return p.indexByPCI(ctx, e.ID)
	}
	// A registration either numbers its cards (JSON, which leaves out a 0,
	// or nine fields) or does not (seven fields); only the former reads a
	// missing number as 0.
	numbered := false
	for _, e := range entries {
		numbered = numbered || e.Index != nil
	}
	var rest, healthy []hamiRegistered
	for _, e := range entries {
		if !e.Health {
			continue
		}
		healthy = append(healthy, e)
		if i, ok := exactly(e); ok {
			if why := take(e, i, true); why != "" {
				return nil, nil, why
			}
			continue
		}
		rest = append(rest, e)
	}
	switch {
	case len(rest) == 0, hv.uuidNames:
	case len(byIndex) == 1 && len(healthy) == 1:
		// One card each side: there is nothing else it could be, and a
		// node with one card has no device nodes that are its alone.
		for i := range byIndex {
			if why := take(rest[0], i, true); why != "" {
				return nil, nil, why
			}
		}
	default:
		numbers, ok := []int(nil), false
		if numbered {
			numbers, ok = registeredNumbers(rest)
		}
		if !ok {
			if numbers, ok = suffixNumbers(rest); !ok {
				ids := make([]string, len(rest))
				for i, e := range rest {
					ids[i] = e.ID
				}
				return nil, nil, fmt.Sprintf("HAMi names this node's cards %s, which match neither the node's card UUIDs nor one number each", strings.Join(ids, ", "))
			}
		}
		for i, e := range rest {
			if why := take(e, numbers[i], false); why != "" {
				return nil, nil, why
			}
		}
	}
	byID = make(map[string]string, len(entries))
	named := map[string]bool{}
	for uuid, c := range cards {
		byID[c.id], named[uuid] = uuid, true
	}
	// A sick card is named the same ways, where that names a card no other
	// entry has; it is only shown, never borrowed.
	for _, e := range entries {
		if e.Health {
			continue
		}
		i, ok := exactly(e)
		if !ok && hv.uuidNames {
			continue
		}
		if !ok && numbered {
			i, ok = 0, true
			if e.Index != nil {
				i = *e.Index
			}
		}
		if !ok {
			if n, found := suffixNumbers([]hamiRegistered{e}); found {
				i, ok = n[0], true
			}
		}
		if uuid := byIndex[i]; ok && uuid != "" && !named[uuid] {
			byID[e.ID], named[uuid] = uuid, true
		}
	}
	return cards, byID, ""
}

// registeredNumbers are the card numbers HAMi registered for entries, when
// they are one each. A JSON registration leaves out a zero index, so a
// missing one reads as 0: two of them are not one number each.
func registeredNumbers(entries []hamiRegistered) ([]int, bool) {
	out := make([]int, len(entries))
	seen := map[int]bool{}
	for i, e := range entries {
		n := 0
		if e.Index != nil {
			n = *e.Index
		}
		if seen[n] {
			return nil, false
		}
		seen[n] = true
		out[i] = n
	}
	return out, true
}

// suffixNumbers are the numbers the entries' names end in ("DCU-3",
// "Ascend910B3-3"), when they are one each.
func suffixNumbers(entries []hamiRegistered) ([]int, bool) {
	out := make([]int, len(entries))
	seen := map[int]bool{}
	for i, e := range entries {
		m := deviceIndexSuffix.FindStringSubmatch(e.ID)
		if m == nil {
			return nil, false
		}
		n, err := strconv.Atoi(m[1])
		if err != nil || seen[n] {
			return nil, false
		}
		seen[n] = true
		out[i] = n
	}
	return out, true
}

// indexByPCI is the number of the node's card at the PCI address id names.
func (p *cardPool) indexByPCI(ctx context.Context, id string) (int, bool) {
	if p.cardBDFs == nil || !pciAddress.MatchString(id) {
		return 0, false
	}
	bdfs, err := p.cardBDFs(ctx)
	if err != nil {
		p.log.Warn("cannot read the cards' PCI addresses to match HAMi's cards", "err", err)
		return 0, false
	}
	want := normalizePCI(id)
	for index, bdf := range bdfs {
		if normalizePCI(bdf) == want {
			return index, true
		}
	}
	return 0, false
}

// cardOfHAMi is the platform's card HAMi's id names, "" when none does.
func (h *hamiNode) cardOfHAMi(id string) string {
	if h == nil {
		return ""
	}
	return h.byID[id]
}

// cardOfHAMiDevice maps a kubelet device ID of HAMi's device plugins to a
// card: "<id>-<share>" (NVIDIA, Ascend), "<id>-fake-<share>" (Hygon),
// "<id>#<share>" (AMD, whose id is then the PCI address). Unlike cardOf it
// never reads the share number as a card number.
func (p *cardPool) cardOfHAMiDevice(ctx context.Context, h *hamiNode, device string) string {
	if card := h.cardOfHAMi(device); card != "" {
		return card
	}
	base := device
	if i := strings.LastIndex(base, "#"); i > 0 {
		base = base[:i]
	} else if m := deviceIndexSuffix.FindStringSubmatch(base); m != nil {
		base = strings.TrimSuffix(strings.TrimSuffix(base, m[0]), "-fake")
	}
	if card := h.cardOfHAMi(base); card != "" {
		return card
	}
	if i, ok := p.indexByPCI(ctx, base); ok {
		byIndex, err := p.cards(ctx)
		if err == nil {
			return byIndex[i]
		}
	}
	return ""
}

// holdCardUnread is a checkHoldCard that could not read the hold pod's
// device nodes, as opposed to one that read another card's.
type holdCardUnread struct{ err error }

func (e holdCardUnread) Error() string { return e.err.Error() }
func (e holdCardUnread) Unwrap() error { return e.err }

// checkHoldCard confirms that the container of a running hold pod got the
// device nodes of the wanted card and of no other card. An error it could not
// read them by is a holdCardUnread.
func (p *cardPool) checkHoldCard(ctx context.Context, pod kubeapi.Pod, want hamiCard) error {
	if p.holdCards == nil {
		return holdCardUnread{fmt.Errorf("the platform cannot see which card's device nodes the hold pod got, and HAMi's card %s is matched to the node's card %d by number only", want.id, want.index)}
	}
	cid := holdContainerID(pod)
	got, err, ok := p.holdReads.get(cid, p.now())
	if !ok {
		got, err = p.holdCards(ctx, pod)
		if ctx.Err() == nil { // the caller giving up says nothing of the container
			p.holdReads.put(cid, got, err, p.now())
		}
	}
	if err != nil {
		return holdCardUnread{fmt.Errorf("cannot read which card's device nodes the hold pod got: %w", err)}
	}
	if len(got) == 1 && got[want.index] {
		return nil
	}
	indexes := make([]int, 0, len(got))
	for i := range got {
		indexes = append(indexes, i)
	}
	sort.Ints(indexes)
	if len(indexes) == 0 {
		return fmt.Errorf("HAMi's card %s should be the node's card %d, but the hold pod got the device nodes of no card", want.id, want.index)
	}
	return fmt.Errorf("HAMi's card %s should be the node's card %d, but the hold pod got the device nodes of card %s; HAMi's device plugin numbers the cards differently from the node's probe", want.id, want.index, joinInts(indexes))
}

func joinInts(ns []int) string {
	s := make([]string, len(ns))
	for i, n := range ns {
		s[i] = strconv.Itoa(n)
	}
	return strings.Join(s, ", ")
}

// holdCardReads are the cards whose device nodes each hold pod's container
// was read to have (checkHoldCard), by container ID. A container's device
// nodes are fixed when it is created, so each is read once; a read that
// failed is tried again after holdReadRetry. scan checks the hold pods after
// every borrow and, while hold pods of an earlier mode remain, on every
// status round, and a read is an exec into the container.
type holdCardReads struct {
	mu   sync.Mutex
	byID map[string]holdCardRead
}

type holdCardRead struct {
	got map[int]bool
	err error
	at  time.Time
}

const (
	holdReadRetry   = time.Minute
	holdReadTimeout = 15 * time.Second
)

// get is what was read of container cid, ok false when it is to be read.
func (r *holdCardReads) get(cid string, now time.Time) (map[int]bool, error, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	e, ok := r.byID[cid]
	if !ok || cid == "" || (e.err != nil && now.Sub(e.at) >= holdReadRetry) {
		return nil, nil, false
	}
	return e.got, e.err, true
}

func (r *holdCardReads) put(cid string, got map[int]bool, err error, now time.Time) {
	if cid == "" {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.byID == nil {
		r.byID = map[string]holdCardRead{}
	}
	r.byID[cid] = holdCardRead{got: got, err: err, at: now}
}

// keep forgets the containers of hold pods that are gone.
func (r *holdCardReads) keep(pods []kubeapi.Pod) {
	live := make(map[string]bool, len(pods))
	for _, pod := range pods {
		live[holdContainerID(pod)] = true
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for cid := range r.byID {
		if !live[cid] {
			delete(r.byID, cid)
		}
	}
}

// holdContainerID is the ID of a hold pod's container, "" before it has one.
func holdContainerID(pod kubeapi.Pod) string {
	for _, cs := range pod.Status.ContainerStatuses {
		if cs.ContainerID != "" {
			_, cid, _ := strings.Cut(cs.ContainerID, "://")
			return cid
		}
	}
	return ""
}

// listCharDevices prints the device number of every character device in a
// container's /dev as "<major>:<minor>" in hex, which stat and find of any
// base image can do.
const listCharDevices = `find /dev -type c -exec stat -c '%t:%T' {} + 2>/dev/null; true`

// holdCardIndexes reads which of the node's cards a running hold pod's
// container has device nodes of: the device numbers in the container's /dev
// against those of each card's own nodes on the host (the nodes every card
// needs, like /dev/kfd, are no card's).
func (d *Driver) holdCardIndexes(ctx context.Context, pod kubeapi.Pod) (map[int]bool, error) {
	cid := holdContainerID(pod)
	if cid == "" {
		return nil, fmt.Errorf("pod %s has no running container", pod.Metadata.Name)
	}
	plan, err := d.devicePlan(ctx)
	if err != nil {
		return nil, err
	}
	byDev := map[string]int{}
	for path, res := range plan.byPath {
		index, err := strconv.Atoi(strings.TrimPrefix(res, cardResourcePrefix))
		if err != nil || !strings.HasPrefix(res, cardResourcePrefix) {
			continue
		}
		dev, err := statDeviceNumber(filepath.Join(firstNonEmpty(d.o.HostRoot, "/"), path))
		if err != nil {
			return nil, fmt.Errorf("read the host's %s: %w", path, err)
		}
		byDev[dev] = index
	}
	if len(byDev) == 0 {
		return nil, fmt.Errorf("the node's cards have no device nodes of their own to compare")
	}
	ctx, cancel := context.WithTimeout(ctx, holdReadTimeout)
	defer cancel()
	out, err := d.o.Images.Exec(ctx, cid, []string{"sh", "-c", listCharDevices})
	if err != nil {
		return nil, fmt.Errorf("list the hold pod's device nodes: %w", err)
	}
	got := map[int]bool{}
	sc := bufio.NewScanner(bytes.NewReader(out))
	for sc.Scan() {
		if index, ok := byDev[strings.ToLower(strings.TrimSpace(sc.Text()))]; ok {
			got[index] = true
		}
	}
	return got, nil
}

// statDeviceNumber is a device node's number as listCharDevices prints it.
func statDeviceNumber(path string) (string, error) {
	var st unix.Stat_t
	if err := unix.Stat(path, &st); err != nil {
		return "", err
	}
	rdev := uint64(st.Rdev) //nolint:unconvert // int32 on darwin
	return fmt.Sprintf("%x:%x", unix.Major(rdev), unix.Minor(rdev)), nil
}
