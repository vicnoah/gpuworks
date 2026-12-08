package main

import (
	"context"
	"encoding/json"
	"io"
	"mime"
	"net"
	"net/http"
	"os"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"
)

// hub answers the Hugging Face and ModelScope requests gpuworks makes, for
// the repositories it read at start, on one listener. The two sites' paths
// do not overlap, so one address serves as the endpoint of a rule for
// either site.
type hub struct {
	repos map[string]*repository
	// rateLimit caps each file response in bytes per second; zero is no cap.
	rateLimit int64
	// lfsBase, when set, is the other address LFS files are redirected to,
	// as the Hub redirects them to its CDN's host; empty keeps them on the
	// hub's own address.
	lfsBase string
	// reachedAt holds the hostnames LFS redirects were issued from. An HTTP
	// client carries Authorization across a redirect to the same hostname
	// (whatever the port) and drops it for another one, so an LFS object
	// refuses a login only on a hostname no redirect came from: the CDN's
	// case, where the Hub's signed URLs refuse one. Only the redirect counts,
	// so a probe of the LFS address under its own name does not make it one.
	reachedAt sync.Map
	// tokens are the Hugging Face tokens taken as a login; any other
	// Authorization is refused as the Hub refuses a bad token.
	tokens map[string]bool
	// private makes every Hugging Face repository need one of tokens, as a
	// private repository does: without one it answers as a missing
	// repository does.
	private bool
	faults  faultQueue
	log     *accessLog
}

func (h *hub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	started := time.Now()
	rec := &recorder{ResponseWriter: w, status: http.StatusOK}
	defer func() {
		// A cut-off answer aborts the handler; it is still logged.
		h.log.write(r, rec.status, rec.bytes, time.Since(started))
	}()
	if strings.HasPrefix(r.URL.Path, "/_fake/") {
		h.faults.control(rec, r)
		return
	}
	if f, ok := h.faults.take(r.URL.Path); ok {
		if f.TruncateAfter == 0 {
			answerFault(rec, r.URL.Path, f)
			return
		}
		h.route(&cutWriter{ResponseWriter: rec, limit: f.TruncateAfter}, r)
		return
	}
	h.route(rec, r)
}

func (h *hub) route(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "Method not allowed"})
		return
	}
	segs := splitPath(r.URL.Path)
	switch {
	case len(segs) >= 3 && segs[0] == "api" && segs[1] == "v1" && segs[2] == "models":
		h.modelScopeAPI(w, r, segs[3:])
	case len(segs) >= 5 && segs[0] == "models" && segs[3] == "resolve":
		h.modelScopeResolve(w, r, segs[1]+"/"+segs[2], segs[4], segs[5:])
	case len(segs) == 2 && segs[0] == "api" && segs[1] == "whoami-v2":
		h.hfWhoami(w, r)
	case len(segs) >= 2 && segs[0] == "api" && segs[1] == "models":
		h.hfAPI(w, r, segs[2:])
	case len(segs) == 4 && segs[0] == "api" && (segs[1] == "organizations" || segs[1] == "users") && segs[3] == "avatar":
		h.hfAvatar(w, segs[2])
	case len(segs) == 4 && segs[0] == "lfs-files":
		h.lfsObject(w, r, segs[1]+"/"+segs[2], segs[3])
	case len(segs) >= 4 && segs[2] == "resolve":
		h.hfResolve(w, r, segs[0]+"/"+segs[1], segs[3], segs[4:])
	default:
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "Not Found"})
	}
}

// splitPath splits an unescaped URL path into its segments.
func splitPath(p string) []string {
	p = strings.Trim(p, "/")
	if p == "" {
		return nil
	}
	return strings.Split(p, "/")
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	raw, _ := json.Marshal(body)
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Content-Length", strconv.Itoa(len(raw)))
	w.WriteHeader(status)
	_, _ = w.Write(raw)
}

// serveFile answers a file with the byte ranges, validators and HEAD
// handling of a static file server; the hubs' CDNs answer the same way.
func (h *hub) serveFile(w http.ResponseWriter, r *http.Request, file *repoFile, etag string) {
	f, err := os.Open(file.Disk)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Internal Error"})
		return
	}
	defer f.Close()
	contentType := mime.TypeByExtension(path.Ext(file.Path))
	if contentType == "" {
		contentType = "application/octet-stream"
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("ETag", `"`+etag+`"`)
	var out http.ResponseWriter = w
	if h.rateLimit > 0 {
		out = &pacedWriter{ResponseWriter: w, ctx: r.Context(), rate: h.rateLimit, started: time.Now()}
	}
	http.ServeContent(out, r, "", file.ModTime, f)
}

// recorder keeps the status and size of a response for the access log.
type recorder struct {
	http.ResponseWriter
	status int
	bytes  int64
	wrote  bool
}

func (r *recorder) WriteHeader(status int) {
	if !r.wrote {
		r.status, r.wrote = status, true
	}
	r.ResponseWriter.WriteHeader(status)
}

func (r *recorder) Flush() {
	if flusher, ok := r.ResponseWriter.(http.Flusher); ok {
		flusher.Flush()
	}
}

func (r *recorder) Write(p []byte) (int, error) {
	r.wrote = true
	n, err := r.ResponseWriter.Write(p)
	r.bytes += int64(n)
	return n, err
}

// pacedWriter holds a response body to a rate, so a download stays in
// flight long enough to be interrupted.
type pacedWriter struct {
	http.ResponseWriter
	ctx     context.Context
	rate    int64
	started time.Time
	sent    int64
}

func (p *pacedWriter) Write(b []byte) (int, error) {
	written := 0
	for len(b) > 0 {
		chunk := b[:min(len(b), 32<<10)]
		// A chunk leaves once the rate has earned it.
		due := p.started.Add(time.Duration(float64(p.sent+int64(len(chunk))) / float64(p.rate) * float64(time.Second)))
		if wait := time.Until(due); wait > 0 {
			timer := time.NewTimer(wait)
			select {
			case <-timer.C:
			case <-p.ctx.Done():
				timer.Stop()
				return written, p.ctx.Err()
			}
		}
		n, err := p.ResponseWriter.Write(chunk)
		written += n
		p.sent += int64(n)
		if err != nil {
			return written, err
		}
		b = b[n:]
	}
	return written, nil
}

// accessLog writes one JSON line per request when a destination was given.
type accessLog struct {
	mu  sync.Mutex
	out io.Writer
}

func (l *accessLog) write(r *http.Request, status int, bytes int64, took time.Duration) {
	if l == nil || l.out == nil {
		return
	}
	line, _ := json.Marshal(map[string]any{
		"time": time.Now().UTC().Format(time.RFC3339Nano), "remote": r.RemoteAddr,
		"method": r.Method, "host": r.Host, "path": r.URL.Path, "query": r.URL.RawQuery, "range": r.Header.Get("Range"),
		"login":  r.Header.Get("Authorization") != "",
		"status": status, "bytes": bytes, "ms": took.Milliseconds(),
	})
	l.mu.Lock()
	defer l.mu.Unlock()
	_, _ = l.out.Write(append(line, '\n'))
}

// hostname is a Host header without its port, lower-cased.
func hostname(host string) string {
	if name, _, err := net.SplitHostPort(host); err == nil {
		host = name
	}
	return strings.ToLower(strings.Trim(host, "[]"))
}
