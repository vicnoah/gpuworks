package search

// LoadModel is how a document drives load. A closed-loop document keeps a
// number of sessions in flight and ends each point after its request count
// (RequestsForPoint); an open-loop document sends requests at an arrival
// rate for a window of PointDurationSeconds.
type LoadModel string

const (
	LoadClosedLoop LoadModel = "closed_loop"
	LoadOpenLoop   LoadModel = "open_loop"
)

// LoadModel is the load model the document's points run under.
func (d Document) LoadModel() LoadModel {
	if d.OpenLoop() {
		return LoadOpenLoop
	}
	return LoadClosedLoop
}

// fieldLoadModels says, for every field of Document by its wire name, which
// load model's points read it; "" is a field both read.
// TestEveryDocumentFieldHasALoadModel fails for a field added without a row,
// and TestInapplicableFieldsFollowTheLoadModelOfEveryField keeps the checks
// InapplicableFields spells out field by field in step with it.
//
// request_rates is the field that selects the open loop, so it never makes a
// document carry a field its load model does not read.
var fieldLoadModels = map[string]LoadModel{
	"concurrency":                   LoadClosedLoop,
	"fixed_concurrency":             LoadClosedLoop,
	"isl":                           "",
	"osl":                           "",
	"max_concurrency":               LoadClosedLoop,
	"min_throughput_gain":           LoadClosedLoop,
	"requests_per_point_multiplier": LoadClosedLoop,
	"sessions_per_point":            LoadClosedLoop,
	"objective":                     "",
	"metric":                        "",
	"request_rates":                 LoadOpenLoop,
	"burstiness":                    LoadOpenLoop,
	"max_in_flight":                 LoadOpenLoop,
	"point_duration_s":              LoadOpenLoop,
	"warmup_requests":               "",
	"request_timeout_s":             "",
	"max_avg_ttft":                  "",
	"max_p99_ttft":                  "",
	"max_avg_tpot":                  "",
	"max_p99_tpot":                  "",
	"max_avg_latency":               "",
	"max_p99_latency":               "",
	"max_rps":                       "",
	"max_tps":                       "",
	"min_rps":                       "",
	"min_tps":                       "",
	"min_interactivity":             "",
	"min_session_completion":        "",
	"max_per_user_total_tps":        "",
	"min_per_user_total_tps":        "",
	"max_per_user_output_tps":       "",
	"min_per_user_output_tps":       "",
}

// InapplicableFields are the open-loop fields a closed-loop document sets,
// by wire name in Document order. Its points end after their request count,
// so an arrival shape or window stored with them would be a plan the run
// never follows (docs/dev/benchmark-reporting-standard.md: the plan states
// how the run ends).
//
// The other direction is not refused: the console sends the closed-loop
// requests_per_point_multiplier with every parameter-scan run, open loop
// included, so refusing it would refuse the console's own requests.
func (d Document) InapplicableFields() []string {
	if d.OpenLoop() {
		return nil
	}
	var out []string
	if d.Burstiness != 0 {
		out = append(out, "burstiness")
	}
	if d.MaxInFlight != 0 {
		out = append(out, "max_in_flight")
	}
	if d.PointDurationSeconds != 0 {
		out = append(out, "point_duration_s")
	}
	return out
}
