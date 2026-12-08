package fakedigitalocean

import (
	"fmt"
	"time"
)

// The objects the fake answers with, shaped like the DigitalOcean API's
// (https://docs.digitalocean.com/reference/api/digitalocean/), trimmed to
// the fields a client reads and the ones every object carries.

type gpuInfo struct {
	Model string
	Count int
	VRAM  int // GiB
}

type size struct {
	Slug        string
	PriceHourly float64
	Memory      int // MiB
	VCPUs       int
	Disk        int // GiB
	Regions     []string
	GPU         *gpuInfo
}

// catalog is the account's size list: GPU droplet sizes as the API names
// them, and one plain size.
var catalog = []size{
	{Slug: "gpu-h100x1-80gb", PriceHourly: 3.39, Memory: 245760, VCPUs: 20, Disk: 720, Regions: []string{"nyc2", "tor1", "atl1"}, GPU: &gpuInfo{"nvidia_h100", 1, 80}},
	{Slug: "gpu-h100x8-640gb", PriceHourly: 23.92, Memory: 1966080, VCPUs: 160, Disk: 2046, Regions: []string{"nyc2", "tor1", "atl1"}, GPU: &gpuInfo{"nvidia_h100", 8, 640}},
	{Slug: "gpu-4000adax1-20gb", PriceHourly: 0.76, Memory: 32768, VCPUs: 8, Disk: 500, Regions: []string{"tor1", "atl1"}, GPU: &gpuInfo{"nvidia_rtx4000_ada", 1, 20}},
	{Slug: "gpu-6000adax1-48gb", PriceHourly: 1.57, Memory: 65536, VCPUs: 8, Disk: 500, Regions: []string{"tor1", "atl1"}, GPU: &gpuInfo{"nvidia_rtx6000_ada", 1, 48}},
	{Slug: "gpu-l40sx1-48gb", PriceHourly: 1.57, Memory: 65536, VCPUs: 8, Disk: 500, Regions: []string{"tor1", "atl1"}, GPU: &gpuInfo{"nvidia_l40s", 1, 48}},
	{Slug: "gpu-mi300x1-192gb", PriceHourly: 1.99, Memory: 245760, VCPUs: 20, Disk: 720, Regions: []string{"atl1"}, GPU: &gpuInfo{"amd_mi300x", 1, 192}},
	{Slug: "s-2vcpu-4gb", PriceHourly: 0.03571, Memory: 4096, VCPUs: 2, Disk: 80, Regions: []string{"nyc1", "nyc2", "nyc3", "tor1", "atl1", "ams3", "sfo3"}},
}

// regions are the region slugs the API knows.
var regions = map[string]string{
	"nyc1": "New York 1", "nyc2": "New York 2", "nyc3": "New York 3", "tor1": "Toronto 1",
	"atl1": "Atlanta 1", "ams3": "Amsterdam 3", "sfo3": "San Francisco 3",
}

// images are the image slugs a create accepts: the GPU base images and two
// distribution images.
var images = map[string]map[string]any{
	"gpu-h100x1-base":  {"id": 191457505, "name": "NVIDIA AI/ML Ready", "distribution": "Ubuntu", "type": "base"},
	"gpu-h100x8-base":  {"id": 191457800, "name": "NVIDIA AI/ML Ready with NVLink", "distribution": "Ubuntu", "type": "base"},
	"gpu-amd-base":     {"id": 191458000, "name": "AMD AI/ML Ready", "distribution": "Ubuntu", "type": "base"},
	"ubuntu-22-04-x64": {"id": 129211873, "name": "22.04 (LTS) x64", "distribution": "Ubuntu", "type": "base"},
	"ubuntu-24-04-x64": {"id": 160937187, "name": "24.04 (LTS) x64", "distribution": "Ubuntu", "type": "base"},
}

func findSize(slug string) *size {
	for i := range catalog {
		if catalog[i].Slug == slug {
			return &catalog[i]
		}
	}
	return nil
}

func (s size) inRegion(region string) bool {
	for _, r := range s.Regions {
		if r == region {
			return true
		}
	}
	return false
}

func (s size) json() map[string]any {
	out := map[string]any{
		"slug": s.Slug, "memory": s.Memory, "vcpus": s.VCPUs, "disk": s.Disk, "transfer": 10.0,
		"price_monthly": float64(int(s.PriceHourly*672*100)) / 100, "price_hourly": s.PriceHourly,
		"regions": s.Regions, "available": true, "description": s.Slug, "networking_throughput": 10000,
		"disk_info": []any{map[string]any{"type": "local", "size": map[string]any{"amount": s.Disk, "unit": "gib"}}},
	}
	if s.GPU != nil {
		out["gpu_info"] = map[string]any{"count": s.GPU.Count, "model": s.GPU.Model, "vram": map[string]any{"amount": s.GPU.VRAM, "unit": "gib"}}
	}
	return out
}

// droplet is one droplet and the transition it is in, if any: a new
// droplet becomes active, a power action switches it, once the settle time
// has passed.
type droplet struct {
	ID        int64
	Name      string
	Status    string // new | active | off
	Size      *size
	Region    string
	Image     string
	Tags      []string
	SSHKeys   []int64
	Created   time.Time
	PublicIP  string
	PrivateIP string
	// next is the status the droplet reaches at settleAt.
	next     string
	settleAt time.Time
}

func (d *droplet) settle(now time.Time) {
	if d.next == "" || now.Before(d.settleAt) {
		return
	}
	d.Status, d.next = d.next, ""
}

func (d *droplet) json() map[string]any {
	v4 := []any{}
	// Addresses are assigned while the droplet boots; a "new" one has none.
	if d.Status != "new" {
		v4 = append(v4,
			map[string]any{"ip_address": d.PrivateIP, "netmask": "255.255.240.0", "gateway": "10.0.0.1", "type": "private"},
			map[string]any{"ip_address": d.PublicIP, "netmask": "255.255.240.0", "gateway": "203.0.113.1", "type": "public"})
	}
	image := map[string]any{"slug": d.Image, "public": true, "regions": []string{d.Region}, "created_at": "2025-06-01T00:00:00Z", "min_disk_size": 20}
	for k, v := range images[d.Image] {
		image[k] = v
	}
	tags := d.Tags
	if tags == nil {
		tags = []string{}
	}
	return map[string]any{
		"id": d.ID, "name": d.Name, "memory": d.Size.Memory, "vcpus": d.Size.VCPUs, "disk": d.Size.Disk,
		"locked": false, "status": d.Status, "kernel": nil, "created_at": d.Created.UTC().Format(time.RFC3339),
		"features": []string{"monitoring", "droplet_agent", "private_networking"}, "backup_ids": []any{}, "snapshot_ids": []any{},
		"next_backup_window": nil, "volume_ids": []any{}, "image": image, "size": d.Size.json(), "size_slug": d.Size.Slug,
		"networks": map[string]any{"v4": v4, "v6": []any{}},
		"region":   map[string]any{"slug": d.Region, "name": regions[d.Region], "available": true, "features": []string{"metadata", "install_agent"}, "sizes": []string{}},
		"tags":     tags, "vpc_uuid": "5a4981aa-9653-4bd1-bef5-d6bff52042e4",
	}
}

func actionJSON(id int64, kind string, d *droplet, started time.Time) map[string]any {
	return map[string]any{
		"id": id, "status": "in-progress", "type": kind, "started_at": started.UTC().Format(time.RFC3339), "completed_at": nil,
		"resource_id": d.ID, "resource_type": "droplet", "region_slug": d.Region,
		"region": map[string]any{"slug": d.Region, "name": regions[d.Region], "available": true},
	}
}

func addressFor(id int64) (public, private string) {
	n := id%250 + 2
	return fmt.Sprintf("203.0.113.%d", n), fmt.Sprintf("10.0.0.%d", n)
}
