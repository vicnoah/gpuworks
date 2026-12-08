package enginelog

import (
	"net/http"
	"regexp"
	"strconv"
	"strings"
)

var postAccessRE = regexp.MustCompile(`"POST ([^" ]+) HTTP/[0-9.]+" ([0-9]{3})\b`)
var ascendHostAllocRE = regexp.MustCompile(`Resource_Error_Insufficient_Host_Memory\((EL[0-9]+)\): Failed to allocate ([0-9]+) bytes host memory\b`)

// vLLM's utility RPC returns the worker exception text inside the response
// before appending a traceback hint. The exception can span lines or contain quotes.
var workerRPCResponseRE = regexp.MustCompile(`(?s)^Call to [A-Za-z_][A-Za-z0-9_]* method failed: Worker failed with error '(.*)', please ` + checkStackTraceAbove + `$`)

const ascendHostAllocator = "aclrtMallocHostWithCfg"
const sleepInvocationFailed = "Invocation of sleep method failed"

// SleepResponseCause classifies the full exception before reducing a multiline
// response to its display text. A bare wrapper directs the caller to the log.
func SleepResponseCause(message string) (string, *Cause) {
	message = strings.TrimSpace(message)
	if match := workerRPCResponseRE.FindStringSubmatch(message); match != nil {
		message = strings.TrimSpace(match[1])
	}
	if http.DetectContentType([]byte(message)) != "text/plain; charset=utf-8" {
		return "", nil
	}
	lines := strings.FieldsFunc(message, func(r rune) bool { return r == '\r' || r == '\n' })
	if _, cause := sleepExceptionCause(lines, nil); cause != nil {
		return "", cause
	}
	if strings.ContainsAny(message, "\r\n") {
		message = RootCause(message)
	}
	if isWrapperCause(message) {
		return "", nil
	}
	return message, nil
}

// SleepFailureCause correlates the last sleep request with vLLM's sleep
// exceptions. Access records and tracebacks come from different processes
// and can arrive in either order. An unmatched attempt in the retained tail
// makes attribution ambiguous. It returns a raw exception or a classified
// cause; insufficient evidence yields an empty detail and nil cause.
func SleepFailureCause(text, requestURI string, status int) (detail string, cause *Cause) {
	lines := strings.Split(ansiRE.ReplaceAllString(text, ""), "\n")
	endpoint, _, _ := strings.Cut(requestURI, "?")
	code := strconv.Itoa(status)
	var failedRequests, sleepExceptions, lastException int
	var lastRequestMatches bool
	var source string
	for i, raw := range lines {
		line := strings.TrimSpace(raw)
		if strings.HasSuffix(line, sleepInvocationFailed) {
			prefix, message := splitLogRecord(line)
			if message == sleepInvocationFailed {
				sleepExceptions++
				lastException, source = i, prefix
			}
		}
		if access := postAccessRE.FindStringSubmatch(line); access != nil {
			path, _, _ := strings.Cut(access[1], "?")
			if path == endpoint {
				lastRequestMatches = access[1] == requestURI && access[2] == code
				if access[2] == code {
					failedRequests++
				}
			}
		}
		// Two outstanding records of the same kind cannot be paired without
		// a shared request ID, even if the final totals agree.
		if sleepExceptions > failedRequests+1 || failedRequests > sleepExceptions+1 {
			return "", nil
		}
	}
	if !lastRequestMatches || sleepExceptions != failedRequests {
		return "", nil
	}
	return sleepExceptionCause(lines[lastException+1:], &source)
}

// vLLM repeats the log record's prefix (process, time and call site) on
// each traceback line. Other records can be interleaved within it.
func splitLogRecord(line string) (prefix, message string) {
	line = strings.TrimSpace(line)
	tag := processTagRE.FindString(line)
	end := len(tag) + len(logHeaderRE.FindString(line[len(tag):]))
	return strings.TrimSpace(line[:end]), strings.TrimSpace(line[end:])
}

// For a log record, only its source can supply evidence, up to the next
// invocation. A nil logSource denotes the HTTP exception itself: its lines
// are untagged and its first line may be str(e) without a Python class.
func sleepExceptionCause(lines []string, logSource *string) (string, *Cause) {
	source := ""
	if logSource != nil {
		source = *logSource
	}
	var cause string
	var pinned bool
	var allocation []string
	for i, raw := range lines {
		prefix, line := splitLogRecord(raw)
		if prefix != source {
			continue
		}
		if logSource != nil && strings.HasPrefix(line, "Invocation of ") && strings.HasSuffix(line, " method failed") {
			break
		}
		allocator := strings.Contains(line, ascendHostAllocator)
		namedException := exceptionLineRE.MatchString(line) || strings.HasPrefix(line, "Exception: ")
		if (namedException || (logSource == nil && i == 0 && allocator)) && !isWrapperCause(line) {
			if source == "" && cause != "" && cause != line {
				return "", nil
			}
			cause = line
			pinned = pinned || allocator
		}
		for _, m := range ascendHostAllocRE.FindAllStringSubmatch(line, -1) {
			if source == "" && allocation != nil && (m[1] != allocation[1] || m[2] != allocation[2]) {
				return "", nil
			}
			allocation = m
		}
	}
	// CANN and torch report different parts of the same allocation failure.
	if pinned && allocation != nil && len(allocation[1]) <= lastErrorMax {
		if n, err := strconv.ParseInt(allocation[2], 10, 64); err == nil && n > 0 {
			return "", &Cause{Code: CodePinnedHostAllocationFailed, NeededBytes: n, NativeCode: allocation[1]}
		}
	}
	return bound(cause), nil
}
