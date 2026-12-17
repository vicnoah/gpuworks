package download

import (
	"net/http"
	"testing"
	"time"
)

func TestStatusErrorCarriesTheWaitOfAThrottledAnswerOnly(t *testing.T) {
	header := http.Header{"Retry-After": {"9"}}
	for code, throttled := range map[int]bool{429: true, 503: true, 500: false, 403: false, 404: false} {
		e := statusError(&http.Response{StatusCode: code, Header: header}, "x")
		if e.Throttled() != throttled {
			t.Errorf("%d: Throttled() = %v", code, e.Throttled())
		}
		answer, ok := AnswerOf(e)
		want := time.Duration(0)
		if throttled {
			want = 9 * time.Second
		}
		if !ok || answer.Throttled() != throttled || answer.Wait != want || e.RetryAfter != want {
			t.Errorf("%d: AnswerOf = %+v, %v; RetryAfter %s; want throttled %v waiting %s", code, answer, ok, e.RetryAfter, throttled, want)
		}
	}
	if _, ok := AnswerOf(nil); ok {
		t.Fatal("nil is no answer")
	}
}
