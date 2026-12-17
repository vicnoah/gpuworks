package obsfan

import (
	"context"
	"errors"
	"slices"
	"sync"

	"gpuworks.ai/gpuworks/internal/server/memberdata"
	"gpuworks.ai/gpuworks/internal/server/tsdb"
)

// View is a read of every member's metric samples shaped as a tsdb.Store,
// for code that reads one through that interface (the monitoring center's
// panels): each query asks the members within the view's context, and the
// view keeps which members did not answer any of them (Coverage). It is
// read-only and serves one answer: a view is opened per request.
type View struct {
	ctx    context.Context
	reader *Reader
	mu     sync.Mutex
	cover  memberdata.Coverage
}

// View opens a read of the members' samples within ctx.
func (r *Reader) View(ctx context.Context) *View {
	return &View{ctx: ctx, reader: r}
}

var _ tsdb.Store = (*View)(nil)

// errReadOnly: a view only reads.
var errReadOnly = errors.New("a read of the members' samples does not write")

// QueryRange is Reader.QueryRange within the view.
func (v *View) QueryRange(metric string, matchers map[string]string, startMS, endMS, stepMS int64) ([]tsdb.Series, error) {
	res, err := v.reader.QueryRange(v.ctx, metric, matchers, startMS, endMS, stepMS)
	if err != nil {
		return nil, err
	}
	v.note(res.Coverage)
	return res.Series, nil
}

// QueryLatest is Reader.LatestMetrics within the view.
func (v *View) QueryLatest(metric string, matchers map[string]string, sinceMS int64, asOfMS ...int64) ([]tsdb.LatestPoint, error) {
	res, err := v.reader.LatestMetrics(v.ctx, metric, matchers, sinceMS, asOfMS...)
	if err != nil {
		return nil, err
	}
	v.note(res.Coverage)
	return res.Points, nil
}

// WriteBatch refuses: a view only reads.
func (v *View) WriteBatch([]tsdb.Sample) error { return errReadOnly }

// Retain refuses: a view only reads.
func (v *View) Retain(context.Context, int64) error { return errReadOnly }

// Close does nothing: the view holds no store of its own.
func (v *View) Close() error { return nil }

// Coverage is the members the view's queries so far did not reach, each
// named once.
func (v *View) Coverage() memberdata.Coverage {
	v.mu.Lock()
	defer v.mu.Unlock()
	return memberdata.Coverage{Partial: v.cover.Partial, Unavailable: slices.Clone(v.cover.Unavailable)}
}

func (v *View) note(c memberdata.Coverage) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.cover = v.cover.Join(c)
}
