package deployment

import (
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/gorm"

	"gpuworks.ai/gpuworks/internal/server/bus"
	"gpuworks.ai/gpuworks/internal/server/store"
	"gpuworks.ai/gpuworks/internal/testenv/memdb"
)

// The deployment list reads its deployments' template specs once for the
// whole list, not once per row, and the page it shows reads them once more
// for its own deployments: a template's sources changing announces nothing
// the list watches (ADR 0038, 2026-12-09 amendment).
func TestListsReadTemplateSpecImagesOncePerListAndOncePerPage(t *testing.T) {
	st, err := store.Open(memdb.DSN(t, ""), bus.New())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	spec := func(sources string) []store.InferenceModel {
		return []store.InferenceModel{{ModelID: "org/chat", Source: "user", Specs: []store.InferenceSpecRow{{
			Name: "general", Engine: "vllm", Image: sourcesImage, ImageSources: sources, Quantization: "bf16",
			WeightSources: `[]`, GPUs: `{}`, Args: `[]`, Env: `{}`,
		}}}}
	}
	if err := st.ImportUserInferenceCatalog(spec(specSources(newSource)), false); err != nil {
		t.Fatal(err)
	}
	template, err := st.InferenceModelByModelID("org/chat")
	if err != nil {
		t.Fatal(err)
	}
	var fromTemplate []*store.Deployment
	for i := 0; i < 4; i++ {
		dep := sourcesDeployment(oldSource)
		dep.Name, dep.ServedName, dep.TemplateID = "chat-"+strconv.Itoa(i), "chat-"+strconv.Itoa(i), template.ID
		dep.CatalogSelectionSnapshot = `{"image":"vllm/vllm-openai:v0.10.1","image_sources":["quay.io/old/vllm-openai:v0.10.1"],"spec_name":"general","spec_source":"user","template_id":` + jsonUint(template.ID) + `}`
		created, err := createDeployment(st, dep)
		if err != nil {
			t.Fatal(err)
		}
		fromTemplate = append(fromTemplate, created)
	}
	if _, err := createDeployment(st, &store.Deployment{Name: "plain", ServedName: "plain", Engine: "vllm", State: store.DeployActive}); err != nil {
		t.Fatal(err)
	}

	var specReads atomic.Int64
	if err := st.DB().Callback().Query().After("gorm:query").Register("test:list_spec_reads", func(tx *gorm.DB) {
		if tx.Statement.Table == "inference_specs" {
			specReads.Add(1)
		}
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.DB().Callback().Query().Remove("test:list_spec_reads") })
	outdated := func(rows Rows, dep *store.Deployment) bool {
		image, ok := rows.TemplateSpecImage(dep)
		return ok && ImageSourcesOutdated(dep, image, true)
	}

	lists := NewLists(st, nil, time.Now)
	rows, err := lists.Rows()
	if err != nil {
		t.Fatal(err)
	}
	if got := specReads.Load(); got != 1 {
		t.Fatalf("the list read the specs %d times, want once", got)
	}
	for _, dep := range fromTemplate {
		if !outdated(rows, dep) {
			t.Fatalf("%s is not marked outdated", dep.Name)
		}
	}
	if got := specReads.Load(); got != 1 {
		t.Fatalf("marking the rows read the specs again: %d reads", got)
	}

	// The template goes back to the deployments' sources. The snapshot keeps
	// what it read; the page reads its own deployments' specs again, once.
	if err := st.ImportUserInferenceCatalog(spec(specSources(oldSource)), true); err != nil {
		t.Fatal(err)
	}
	specReads.Store(0)
	rows, err = lists.Rows()
	if err != nil {
		t.Fatal(err)
	}
	page, err := rows.Fresh([]uint{fromTemplate[0].ID, fromTemplate[1].ID})
	if err != nil {
		t.Fatal(err)
	}
	if got := specReads.Load(); got != 1 {
		t.Fatalf("the page read the specs %d times, want once", got)
	}
	if outdated(page, fromTemplate[0]) || outdated(page, fromTemplate[1]) {
		t.Fatal("the page still marks its deployments outdated after the template changed back")
	}
	if !outdated(page, fromTemplate[2]) {
		t.Fatal("a deployment off the page lost the snapshot's mark")
	}
}
